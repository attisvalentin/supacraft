//go:build e2e

package storage

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// These run against emulators; CONTRIBUTING.md says how to start them.

// emulator returns the URL in the environment variable name. Without it the
// test is skipped, except in CI, where that would hide a broken setup.
func emulator(t *testing.T, name string) string {
	t.Helper()
	v := strings.TrimRight(os.Getenv(name), "/")
	if v == "" {
		if os.Getenv("CI") != "" {
			t.Fatalf("%s is not set", name)
		}
		t.Skipf("%s is not set", name)
	}
	return v
}

func bucketName() string { return "e2e-" + strings.ToLower(rand.Text()) }

func TestS3Driver(t *testing.T) {
	bucket := bucketName()
	d, err := NewS3Driver(map[string]any{
		"endpoint": emulator(t, "E2E_S3_ENDPOINT"), "region": "us-east-1",
		"key": "supacraft", "secret": "supacraft-secret", "bucket": bucket,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.client.CreateBucket(t.Context(), &s3.CreateBucketInput{Bucket: aws.String(bucket)}); err != nil {
		t.Fatal(err)
	}
	testRoundTrip(t, d)
}

func TestAzureDriver(t *testing.T) {
	// The emulator's published account, the same for everyone.
	const (
		account = "devstoreaccount1"
		key     = "Eby8vdM02xNOcqFlqUwJPLlmEtlCDXJ1OUzFT50uSRZ6IFsuFq2UVErCz4I6tq/K1SZFPTOtr/KBHBeksoGMGw=="
	)
	container := bucketName()
	d, err := newAzureDriver(emulator(t, "E2E_AZURE_ENDPOINT")+"/"+account+"/", account, key, container)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.client.CreateContainer(t.Context(), container, nil); err != nil {
		t.Fatal(err)
	}
	testRoundTrip(t, d)
}

func TestGCSDriver(t *testing.T) {
	// The Google client reads this variable itself and then skips sign-in.
	t.Setenv("STORAGE_EMULATOR_HOST", emulator(t, "E2E_GCS_ENDPOINT"))
	bucket := bucketName()
	d, err := NewGCSDriver(map[string]any{"key_file": serviceAccountJSON(t), "bucket": bucket})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.client.Bucket(bucket).Create(t.Context(), "e2e", nil); err != nil {
		t.Fatal(err)
	}
	testRoundTrip(t, d)
}

// serviceAccountJSON returns a well-formed key file with a throwaway key.
func serviceAccountJSON(t *testing.T) string {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(map[string]string{
		"type": "service_account", "project_id": "e2e", "private_key_id": "e2e",
		"client_email": "e2e@e2e.iam.gserviceaccount.com",
		"token_uri":    "https://oauth2.googleapis.com/token",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
