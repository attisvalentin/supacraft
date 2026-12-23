//go:build e2e

// Package e2e builds the supacraft binary and uses it the way people do: over
// the command line and HTTP. CONTRIBUTING.md says how to run it.
package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

var bin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "supacraft-e2e")
	if err != nil {
		log.Fatal(err)
	}
	bin = filepath.Join(dir, "supacraft")
	if out, err := exec.Command("go", "build", "-o", bin, "..").CombinedOutput(); err != nil {
		log.Fatalf("build: %v\n%s", err, out)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// One project on its own: init, serve, accounts, an endpoint and files.
func TestProject(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	run(t, home, nil, "", "init", "demo", "-C", dir)
	edit(t, dir, func(cfg map[string]any) { addPosts(cfg, "title") })
	run(t, home, nil, "", "validate", "-C", dir)

	t.Run("local storage", func(t *testing.T) {
		edit(t, dir, func(cfg map[string]any) {
			cfg["api_settings"] = map[string]any{"storage": map[string]any{"driver": "local"}}
		})
		stop, api := serve(t, home, nil, "-C", dir)
		token := signUp(t, api)
		if code, body := api.json("POST", "/fn/posts", "", `{"title":"Hi"}`); code != 401 {
			t.Fatalf("post without a token: %d %s", code, body)
		}
		if code, body := api.json("POST", "/fn/posts", token, `{"title":"Hi"}`); code != 201 {
			t.Fatalf("post: %d %s", code, body)
		}
		files(t, api)

		// Data survives a restart.
		stop()
		_, api = serve(t, home, nil, "-C", dir)
		if code, body := api.json("GET", "/fn/posts", "", ""); code != 200 || !strings.Contains(body, `"Hi"`) {
			t.Fatalf("posts after a restart: %d %s", code, body)
		}
	})

	t.Run("s3 storage", func(t *testing.T) {
		endpoint := os.Getenv("E2E_S3_ENDPOINT")
		if endpoint == "" {
			if os.Getenv("CI") != "" {
				t.Fatal("E2E_S3_ENDPOINT is not set")
			}
			t.Skip("E2E_S3_ENDPOINT is not set")
		}
		bucket := fmt.Sprintf("e2e-%d", time.Now().UnixNano())
		client := s3.New(s3.Options{
			BaseEndpoint: aws.String(endpoint), UsePathStyle: true, Region: "us-east-1",
			Credentials: credentials.NewStaticCredentialsProvider("supacraft", "supacraft-secret", ""),
		})
		if _, err := client.CreateBucket(t.Context(), &s3.CreateBucketInput{Bucket: aws.String(bucket)}); err != nil {
			t.Fatal(err)
		}
		edit(t, dir, func(cfg map[string]any) {
			cfg["api_settings"] = map[string]any{"storage": map[string]any{"driver": "s3", "config": map[string]any{
				"endpoint": endpoint, "region": "us-east-1", "bucket": bucket,
				"key": "supacraft", "secret": "${S3_SECRET}",
			}}}
		})
		if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("S3_SECRET=supacraft-secret\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, api := serve(t, home, nil, "-C", dir)
		files(t, api)
	})
}

// A central server: a deploy waits for its secrets, goes live without a
// restart, and a second one migrates the table and keeps its rows.
func TestDeploy(t *testing.T) {
	dir, home, data := t.TempDir(), t.TempDir(), t.TempDir()
	admin := "SUPACRAFT_ADMIN_SECRET=" + strings.Repeat("e2e", 12)
	_, api := serve(t, home, []string{admin}, "--data-dir", data)
	api.tenant = "shop"
	env := []string{admin, "SUPACRAFT_SERVER=" + api.url}

	run(t, home, nil, "", "init", "shop", "-C", dir)
	edit(t, dir, func(cfg map[string]any) {
		addPosts(cfg, "title")
		cfg["api_settings"] = map[string]any{"env": map[string]any{"GREETING": "${GREETING}"}}
		cfg["functions"].(map[string]any)["greet"] = map[string]any{
			"route": map[string]any{"path": "/fn/greet", "method": "GET"},
			"steps": []any{map[string]any{"type": "response", "status_code": 200, "data": map[string]any{"text": "{{env.GREETING}}"}}},
		}
	})

	if out, err := command(home, env, "", "deploy", "-C", dir); err == nil || !strings.Contains(out, "secrets set GREETING") {
		t.Fatalf("deploy with a missing secret: %v\n%s", err, out)
	}
	if out := run(t, home, env, "hello from the server\n", "secrets", "set", "GREETING", "-C", dir); strings.Contains(out, "hello from") {
		t.Fatalf("secret value printed: %s", out)
	}
	run(t, home, env, "", "deploy", "-C", dir)
	api.eventually("/fn/greet", "hello from the server")

	token := signUp(t, api)
	if code, body := api.json("POST", "/fn/posts", token, `{"title":"Kept"}`); code != 201 {
		t.Fatalf("post: %d %s", code, body)
	}
	edit(t, dir, func(cfg map[string]any) { addPosts(cfg, "title", "subtitle") })
	run(t, home, env, "", "deploy", "-C", dir)
	api.eventually("/fn/posts", `"subtitle"`)
	api.eventually("/fn/posts", `"Kept"`)

	run(t, home, env, "", "tenants", "disable", "shop", "-C", dir)
	api.eventuallyStatus("/fn/posts", 503)
}

// addPosts sets the posts table, with these text columns, and its endpoints.
func addPosts(cfg map[string]any, columns ...string) {
	cols := []any{map[string]any{"name": "id", "type": "uuid", "primary": true}}
	for _, c := range columns {
		cols = append(cols, map[string]any{"name": c, "type": "varchar"})
	}
	cfg["schema"] = map[string]any{"tables": []any{map[string]any{"name": "posts", "columns": cols}}}
	fns, _ := cfg["functions"].(map[string]any)
	if fns == nil {
		fns = map[string]any{}
		cfg["functions"] = fns
	}
	fns["list_posts"] = map[string]any{
		"route": map[string]any{"path": "/fn/posts", "method": "GET"},
		"steps": []any{
			map[string]any{"type": "db.select", "table": "posts", "assign": "posts"},
			map[string]any{"type": "response", "status_code": 200, "data": map[string]any{"posts": "{{posts}}"}},
		},
	}
	fns["create_post"] = map[string]any{
		"route": map[string]any{"path": "/fn/posts", "method": "POST", "auth_required": true},
		"steps": []any{
			map[string]any{"type": "db.insert", "table": "posts", "assign": "post", "data": map[string]any{"title": "{{request.title}}"}},
			map[string]any{"type": "response", "status_code": 201, "data": map[string]any{"post": "{{post}}"}},
		},
	}
}

func edit(t *testing.T, dir string, change func(map[string]any)) {
	t.Helper()
	path := filepath.Join(dir, "supacraft.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	change(cfg)
	if raw, err = json.MarshalIndent(cfg, "", "  "); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

// newCommand runs the binary without the caller's own settings.
func newCommand(home string, env []string, args ...string) *exec.Cmd {
	cmd := exec.Command(bin, args...)
	cmd.Env = append([]string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}, env...)
	return cmd
}

func command(home string, env []string, stdin string, args ...string) (string, error) {
	cmd := newCommand(home, env, args...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func run(t *testing.T, home string, env []string, stdin string, args ...string) string {
	t.Helper()
	out, err := command(home, env, stdin, args...)
	if err != nil {
		t.Fatalf("supacraft %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// serve starts `supacraft serve` and waits until it accepts connections. stop
// interrupts it and checks that it exits cleanly; the test's end does too.
func serve(t *testing.T, home string, env []string, args ...string) (stop func(), a *api) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	_, port, _ := net.SplitHostPort(addr)

	var out bytes.Buffer
	cmd := newCommand(home, env, append([]string{"serve", "--host", "127.0.0.1", "--port", port}, args...)...)
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	stopped := false
	stop = func() {
		if stopped {
			return
		}
		stopped = true
		cmd.Process.Signal(os.Interrupt)
		select {
		case err := <-exited:
			if err != nil {
				t.Errorf("serve: %v", err)
			}
		case <-time.After(15 * time.Second):
			cmd.Process.Kill()
			<-exited
			t.Error("serve didn't stop")
		}
		if t.Failed() {
			t.Logf("server output:\n%s", out.String())
		}
	}
	t.Cleanup(stop)

	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			return stop, &api{t: t, url: "http://" + addr}
		}
		if time.Now().After(deadline) {
			t.Fatal("serve doesn't accept connections")
		}
	}
}

type api struct {
	t      *testing.T
	url    string
	tenant string
}

func (a *api) do(method, path, token, contentType string, body io.Reader) (int, string) {
	a.t.Helper()
	req, err := http.NewRequestWithContext(a.t.Context(), method, a.url+path, body)
	if err != nil {
		a.t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if a.tenant != "" {
		req.Header.Set("X-Tenant-ID", a.tenant)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		a.t.Fatal(err)
	}
	return res.StatusCode, string(raw)
}

func (a *api) json(method, path, token, body string) (int, string) {
	a.t.Helper()
	return a.do(method, path, token, "application/json", strings.NewReader(body))
}

// The server notices tenant changes by polling every two seconds.
func (a *api) wait(path, want string, ok func(int, string) bool) {
	a.t.Helper()
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		code, body := a.json("GET", path, "", "")
		if ok(code, body) {
			return
		}
		if time.Now().After(deadline) {
			a.t.Fatalf("GET %s: want %s, still %d %s", path, want, code, body)
		}
	}
}

func (a *api) eventually(path, want string) {
	a.t.Helper()
	a.wait(path, want, func(code int, body string) bool { return code == 200 && strings.Contains(body, want) })
}

func (a *api) eventuallyStatus(path string, want int) {
	a.t.Helper()
	a.wait(path, fmt.Sprint(want), func(code int, _ string) bool { return code == want })
}

// signUp registers a user, logs in and returns the access token.
func signUp(t *testing.T, a *api) string {
	t.Helper()
	const user = `{"email":"a@example.com","password":"Secret123!"}`
	if code, body := a.json("POST", "/auth/register", "", user); code != 201 {
		t.Fatalf("register: %d %s", code, body)
	}
	code, body := a.json("POST", "/auth/login", "", user)
	var res struct{ Data struct{ Token string } }
	if err := json.Unmarshal([]byte(body), &res); err != nil || code != 200 || res.Data.Token == "" {
		t.Fatalf("login: %d %s", code, body)
	}
	return res.Data.Token
}

// files uploads, downloads and deletes a file over HTTP.
func files(t *testing.T, a *api) {
	t.Helper()
	content := strings.Repeat("supacraft ", 20_000)
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	mw.WriteField("folder", "docs")
	fw, _ := mw.CreateFormFile("file", "note.txt")
	io.WriteString(fw, content)
	mw.Close()

	code, body := a.do("POST", "/files", "", mw.FormDataContentType(), &form)
	var res struct{ Data struct{ Path string } }
	if err := json.Unmarshal([]byte(body), &res); err != nil || code != 201 || !strings.HasPrefix(res.Data.Path, "docs/") {
		t.Fatalf("upload: %d %s", code, body)
	}
	path := "/files/" + res.Data.Path
	if code, body := a.json("GET", path, "", ""); code != 200 || body != content {
		t.Fatalf("download: %d, %d bytes, want %d", code, len(body), len(content))
	}
	if code, body := a.json("DELETE", path, "", ""); code != 200 {
		t.Fatalf("delete: %d %s", code, body)
	}
	if code, body := a.json("DELETE", path, "", ""); code != 404 {
		t.Fatalf("delete again: %d %s", code, body)
	}
}
