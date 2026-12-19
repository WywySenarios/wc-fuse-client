package client_test

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/WywySenarios/wc-fuse-client/client"
	"github.com/WywySenarios/wc-fuse/protocol"
)

const (
	exTarget        = "ex-target"
	exUnknownTarget = "ex-unknown-target"
)

// fakeDaemon speaks the control protocol over a unix socket. It stands
// in for the host daemon so this module's tests do not depend on the
// wc-fuse (host) module.
type fakeDaemon struct {
	mu sync.Mutex

	allow []string
	open  int

	lastUnmountSession string
}

func newFakeDaemon(t *testing.T, allow ...string) (*fakeDaemon, string) {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "ctl", "wc-fuse.sock")
	if err := os.MkdirAll(filepath.Dir(socket), 0o711); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	d := &fakeDaemon{allow: allow}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go d.serve(conn)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return d, socket
}

func (d *fakeDaemon) serve(conn net.Conn) {
	defer conn.Close()
	dec := json.NewDecoder(conn)
	enc := json.NewEncoder(conn)
	for {
		var req protocol.Request
		if err := dec.Decode(&req); err != nil {
			return
		}
		var resp protocol.Response
		switch req.Op {
		case protocol.OpMount:
			if !d.allowed(req.ProjectRoot) {
				resp = protocol.Response{Code: protocol.CodeDenied, Error: "not allowed"}
			} else if req.Target != exTarget {
				resp = protocol.Response{Code: protocol.CodeDenied, Error: "target not allowed"}
			} else {
				d.mu.Lock()
				d.open++
				open := d.open
				d.mu.Unlock()
				resp = protocol.Response{OK: true, MountPoint: "/dev/wc/workspace/x", OpenMounts: open}
			}
		case protocol.OpUnmount:
			d.mu.Lock()
			if d.open > 0 {
				d.open--
			}
			d.lastUnmountSession = req.SessionID
			open := d.open
			d.mu.Unlock()
			resp = protocol.Response{OK: true, OpenMounts: open}
		case protocol.OpStatus:
			d.mu.Lock()
			open := d.open
			d.mu.Unlock()
			resp = protocol.Response{OK: true, OpenMounts: open}
		default:
			resp = protocol.Response{Code: protocol.CodeBadRequest, Error: "unknown op"}
		}
		if err := enc.Encode(resp); err != nil {
			return
		}
	}
}

func (d *fakeDaemon) allowed(root string) bool {
	for _, a := range d.allow {
		if root == a || strings.HasPrefix(root, a+"/") {
			return true
		}
	}
	return false
}

func (d *fakeDaemon) unmountSession() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.lastUnmountSession
}

func TestClientRoundTrip(t *testing.T) {
	d, socket := newFakeDaemon(t, "/srv/wc/projects")
	c := client.New(socket, nil)

	mp, err := c.Mount("s1", "/srv/wc/projects/proj", exTarget)
	if err != nil {
		t.Fatalf("Mount: %v", err)
	}
	if mp == "" {
		t.Error("Mount returned an empty mount point")
	}

	if n, err := c.Status(); err != nil || n != 1 {
		t.Errorf("Status = %d, %v; want 1, nil", n, err)
	}

	if err := c.Unmount("s1", "/srv/wc/projects/proj"); err != nil {
		t.Fatalf("Unmount: %v", err)
	}
	if got := d.unmountSession(); got != "s1" {
		t.Errorf("unmount session = %q, want %q", got, "s1")
	}
	if n, err := c.Status(); err != nil || n != 0 {
		t.Errorf("Status after unmount = %d, %v; want 0, nil", n, err)
	}
}

func TestClientRefusesDisallowedRoot(t *testing.T) {
	_, socket := newFakeDaemon(t, "/srv/wc/projects")
	c := client.New(socket, nil)

	if _, err := c.Mount("s1", "/etc", exTarget); err == nil {
		t.Fatal("Mount of a root outside the allowlist must fail")
	}
}

func TestClientDaemonErrorIsTyped(t *testing.T) {
	_, socket := newFakeDaemon(t, "/srv/wc/projects")
	c := client.New(socket, nil)

	_, err := c.Mount("s1", "/etc", exTarget)
	if err == nil {
		t.Fatal("Mount of a root outside the allowlist must fail")
	}
	var perr *protocol.Error
	if !errors.As(err, &perr) {
		t.Fatalf("error is %T, want *protocol.Error", err)
	}
	if perr.Code != protocol.CodeDenied {
		t.Errorf("code = %q, want %q", perr.Code, protocol.CodeDenied)
	}
}

func TestClientUnknownTargetReturnsDeniedError(t *testing.T) {
	_, socket := newFakeDaemon(t, "/srv/wc/projects")
	c := client.New(socket, nil)

	_, err := c.Mount("s1", "/srv/wc/projects/proj", exUnknownTarget)
	if err == nil {
		t.Fatal("Mount with an unknown target must fail")
	}
	var perr *protocol.Error
	if !errors.As(err, &perr) {
		t.Fatalf("error is %T, want *protocol.Error", err)
	}
	if perr.Code != protocol.CodeDenied || perr.Message != "target not allowed" {
		t.Errorf("error = %+v, want code %q message %q", perr, protocol.CodeDenied, "target not allowed")
	}
}
