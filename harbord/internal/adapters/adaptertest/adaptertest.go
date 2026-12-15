// Package adaptertest has helpers shared by the adapter tests.
package adaptertest

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

// FakeZIM returns a minimal ZIM file of the given size (at least 128 bytes) whose header passes the format check.
func FakeZIM(size int) []byte {
	if size < 128 {
		size = 128
	}
	b := make([]byte, size)
	le := binary.LittleEndian
	le.PutUint32(b[0:], 0x044D495A)
	le.PutUint16(b[4:], 6)
	le.PutUint16(b[6:], 1)
	for i := 8; i < 24; i++ {
		b[i] = byte(i)
	}
	le.PutUint32(b[24:], 1)
	le.PutUint32(b[28:], 1)
	le.PutUint64(b[32:], 80)
	le.PutUint64(b[40:], 88)
	le.PutUint64(b[48:], 92)
	le.PutUint64(b[56:], 100)
	le.PutUint32(b[64:], 0)
	le.PutUint32(b[68:], 0xffffffff)
	le.PutUint64(b[72:], uint64(size-16))
	for i := 104; i < size-16; i++ {
		b[i] = byte(i * 7)
	}
	return b
}

// Env returns an adapter environment that uses client and discards logs. A nil client gets one like the daemon's:
// a response header timeout but no overall timeout, since bodies can take minutes.
func Env(t testing.TB, client *http.Client) *core.Env {
	if client == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.ResponseHeaderTimeout = 60 * time.Second
		client = &http.Client{Transport: tr}
	}
	return &core.Env{HTTP: client, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), WorkDir: t.TempDir()}
}

// Request builds a request for a throwaway item with the given adapter and config (marshalled to JSON).
func Request(t testing.TB, adapter string, config any, params model.Params) core.Request {
	t.Helper()
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	it := &manifest.Supply{ID: "test-item", Title: "Test", Source: manifest.Source{Adapter: adapter, Config: raw}}
	return core.Request{Item: it, Config: raw, Params: params}
}

// Roundtrip marshals and unmarshals v so tests exercise the JSON-resumed form of a version.
func Roundtrip(t testing.TB, v *core.Version) *core.Version {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out core.Version
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return &out
}
