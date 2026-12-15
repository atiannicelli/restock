package containers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"
)

// SocketName is the agent's socket in its run folder.
const SocketName = "agent.sock"

// Handler serves the agent's API:
//
//	GET  /status          the Status
//	PUT  /stack           the wanted Stack, or null to stop everything
//	POST /exec            an ExecRequest
//	POST /volume/backup   a VolumeCopy from the volume to its path
//	POST /volume/restore  a VolumeCopy from its path to the volume
func (a *Agent) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, a.Status()) })
	mux.HandleFunc("PUT /stack", func(w http.ResponseWriter, r *http.Request) {
		var s *Stack
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&s); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		if err := a.SetStack(s); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, a.Status())
	})
	mux.HandleFunc("POST /exec", func(w http.ResponseWriter, r *http.Request) {
		var req ExecRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		if err := a.Exec(r.Context(), req); err != nil {
			writeErr(w, statusOf(err), err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	for _, op := range []string{"backup", "restore"} {
		mux.HandleFunc("POST /volume/"+op, func(w http.ResponseWriter, r *http.Request) {
			var v VolumeCopy
			if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&v); err != nil {
				writeErr(w, http.StatusBadRequest, err)
				return
			}
			if err := a.CopyVolume(r.Context(), v, op == "restore"); err != nil {
				writeErr(w, statusOf(err), err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
	}
	return mux
}

func statusOf(err error) int {
	if errors.Is(err, ErrBusy) {
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

// Serve runs the agent and its API on the socket at path until ctx ends. Only the agent's own user can connect.
func (a *Agent) Serve(ctx context.Context, path string) error {
	_ = os.Remove(path)
	l, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		l.Close()
		return err
	}
	srv := &http.Server{Handler: a.Handler(), ReadHeaderTimeout: 10 * time.Second}
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.Run(ctx)
	}()
	go func() {
		<-done
		_ = srv.Close()
	}()
	err = srv.Serve(l)
	<-done
	_ = os.Remove(path)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Client talks to an agent over its socket.
type Client struct {
	hc *http.Client
}

// NewClient returns a client of the agent listening on the socket at path.
func NewClient(path string) *Client {
	d := &net.Dialer{Timeout: 2 * time.Second}
	return &Client{hc: &http.Client{Transport: &http.Transport{
		Proxy:       nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return d.DialContext(ctx, "unix", path) },
	}}}
}

// NewClientWith returns a client that sends requests through h (tests).
func NewClientWith(h http.Handler) *Client {
	return &Client{hc: &http.Client{Transport: handlerTransport{h}}}
}

type handlerTransport struct{ h http.Handler }

func (t handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := &recorder{header: http.Header{}, code: http.StatusOK}
	t.h.ServeHTTP(rec, r)
	return &http.Response{StatusCode: rec.code, Header: rec.header, Body: io.NopCloser(&rec.body), Request: r}, nil
}

type recorder struct {
	header http.Header
	body   bytes.Buffer
	code   int
}

func (r *recorder) Header() http.Header         { return r.header }
func (r *recorder) Write(b []byte) (int, error) { return r.body.Write(b) }
func (r *recorder) WriteHeader(code int)        { r.code = code }

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil || method == http.MethodPut {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://agent"+path, body)
	if err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&e)
		err := fmt.Errorf("containers agent: %s %s: %d %s", method, path, resp.StatusCode, e.Error)
		if resp.StatusCode == http.StatusConflict {
			err = fmt.Errorf("%w: %s", ErrBusy, e.Error)
		}
		return err
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Status returns the agent's status.
func (c *Client) Status(ctx context.Context) (Status, error) {
	var s Status
	err := c.do(ctx, http.MethodGet, "/status", nil, &s)
	return s, err
}

// SetStack sets the wanted stack; nil stops everything.
func (c *Client) SetStack(ctx context.Context, s *Stack) (Status, error) {
	var st Status
	err := c.do(ctx, http.MethodPut, "/stack", s, &st)
	return st, err
}

// Exec runs a command in a container.
func (c *Client) Exec(ctx context.Context, r ExecRequest) error {
	return c.do(ctx, http.MethodPost, "/exec", r, nil)
}

// BackupVolume copies a volume's disk image to path; RestoreVolume copies it back.
func (c *Client) BackupVolume(ctx context.Context, volume, path string) error {
	return c.do(ctx, http.MethodPost, "/volume/backup", VolumeCopy{Volume: volume, Path: path}, nil)
}

func (c *Client) RestoreVolume(ctx context.Context, volume, path string) error {
	return c.do(ctx, http.MethodPost, "/volume/restore", VolumeCopy{Volume: volume, Path: path}, nil)
}
