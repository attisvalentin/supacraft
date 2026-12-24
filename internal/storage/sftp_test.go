package storage

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"testing"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

func TestSFTPDriver(t *testing.T) {
	cfg := map[string]any{
		"host": "127.0.0.1", "port": startSFTP(t), "root": t.TempDir(),
		"username": "demo", "password": "right",
	}
	d, err := NewDriver("sftp", cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	testRoundTrip(t, d)

	cfg["password"] = "wrong"
	d, err = NewDriver("sftp", cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exists(t.Context(), "note.txt"); err == nil {
		t.Fatal("wrong password accepted")
	}
}

// startSFTP runs an SFTP server in this process and returns its port.
func startSFTP(t *testing.T) int {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	conf := &ssh.ServerConfig{PasswordCallback: func(c ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
		if c.User() == "demo" && string(pw) == "right" {
			return nil, nil
		}
		return nil, errors.New("denied")
	}}
	conf.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serveSFTP(c, conf)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func serveSFTP(c net.Conn, conf *ssh.ServerConfig) {
	defer c.Close()
	_, chans, reqs, err := ssh.NewServerConn(c, conf)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			nc.Reject(ssh.UnknownChannelType, "")
			continue
		}
		ch, creqs, err := nc.Accept()
		if err != nil {
			return
		}
		go func() {
			for r := range creqs {
				r.Reply(r.Type == "subsystem", nil)
			}
		}()
		go func() {
			defer ch.Close()
			if srv, err := sftp.NewServer(ch); err == nil {
				srv.Serve()
			}
		}()
	}
}
