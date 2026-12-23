package storage

import (
	"bytes"
	"crypto/rand"
	"io"
	"testing"
)

// testRoundTrip uploads, reads back and deletes files the way the file
// endpoints do.
func testRoundTrip(t *testing.T, d StorageDriver) {
	t.Helper()
	large := make([]byte, 3<<20)
	rand.Read(large)
	for _, f := range []struct {
		name, path string
		data       []byte
	}{
		{"small", "note.txt", []byte("hello")},
		{"large in a folder", "avatars/photo.bin", large},
	} {
		t.Run(f.name, func(t *testing.T) {
			ctx := t.Context()
			if ok, err := d.Exists(ctx, f.path); err != nil || ok {
				t.Fatalf("exists before upload: %v %v", ok, err)
			}
			if err := d.Put(ctx, f.path, bytes.NewReader(f.data), int64(len(f.data))); err != nil {
				t.Fatalf("put: %v", err)
			}
			if ok, err := d.Exists(ctx, f.path); err != nil || !ok {
				t.Fatalf("exists after upload: %v %v", ok, err)
			}
			r, err := d.Get(ctx, f.path)
			if err != nil {
				t.Fatalf("get: %v", err)
			}
			got, err := io.ReadAll(r)
			r.Close()
			if err != nil || !bytes.Equal(got, f.data) {
				t.Fatalf("read back %d bytes, want the %d uploaded (err %v)", len(got), len(f.data), err)
			}
			if err := d.Delete(ctx, f.path); err != nil {
				t.Fatalf("delete: %v", err)
			}
			if ok, err := d.Exists(ctx, f.path); err != nil || ok {
				t.Fatalf("exists after delete: %v %v", ok, err)
			}
			if r, err := d.Get(ctx, f.path); err == nil {
				r.Close()
				t.Fatal("get of a deleted file succeeded")
			}
		})
	}
}

func TestLocalDriver(t *testing.T) {
	testRoundTrip(t, NewLocalDriver(t.TempDir()))
}
