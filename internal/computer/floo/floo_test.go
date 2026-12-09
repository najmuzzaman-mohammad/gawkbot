package floo

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nex-crm/wuphf/internal/computer/box"
)

// fakeFlooAPI is a minimal Floo stand-in: sandboxes are created named,
// listed, resumed, and answer commands with scripted output.
type fakeFlooAPI struct {
	mu        sync.Mutex
	sandboxes map[string]map[string]any
	commands  []string
	nextID    int
	cmdOut    func(command string) (int, string, string)
}

func newFakeFlooAPI() *fakeFlooAPI {
	return &fakeFlooAPI{sandboxes: map[string]map[string]any{}, cmdOut: func(string) (int, string, string) { return 0, "bootstrapped\n", "" }}
}

func (f *fakeFlooAPI) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer floo_test" {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "bad key"})
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		path := strings.TrimPrefix(r.URL.Path, "/")
		parts := strings.Split(path, "/")
		switch {
		case r.Method == http.MethodGet && path == "sandboxes":
			list := []any{}
			for _, s := range f.sandboxes {
				list = append(list, s)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "sandboxes": list})
		case r.Method == http.MethodPost && path == "sandboxes":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			name, _ := body["name"].(string)
			if name == "" {
				t.Errorf("create must carry the deterministic name")
			}
			f.nextID++
			id := "sbx-" + string(rune('a'+f.nextID))
			f.sandboxes[id] = map[string]any{"id": id, "name": name, "state": "starting"}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "sandbox": f.sandboxes[id]})
		case len(parts) == 2 && parts[0] == "sandboxes" && r.Method == http.MethodGet:
			s, ok := f.sandboxes[parts[1]]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if s["state"] == "starting" {
				s["state"] = "running"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "sandbox": s})
		case len(parts) == 2 && parts[0] == "sandboxes" && r.Method == http.MethodDelete:
			delete(f.sandboxes, parts[1])
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case len(parts) == 3 && parts[2] == "commands":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			cmd, _ := body["command"].(string)
			f.commands = append(f.commands, cmd)
			if f.sandboxes[parts[1]]["state"] == "paused" {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "sandbox_not_running"})
				return
			}
			code, out, errOut := f.cmdOut(cmd)
			_ = json.NewEncoder(w).Encode(map[string]any{"exitCode": code, "stdout": out, "stderr": errOut})
		case len(parts) == 3 && parts[2] == "stop":
			f.sandboxes[parts[1]]["state"] = "paused"
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case len(parts) == 3 && parts[2] == "resume":
			f.sandboxes[parts[1]]["state"] = "running"
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "no route " + r.URL.Path})
		}
	})
}

func TestNameForMatchesBoxNaming(t *testing.T) {
	if NameFor("chief-of-staff") != box.NameFor("chief-of-staff") {
		t.Fatalf("a bot must keep the same machine name on either backend")
	}
	a, b := NameFor("cos"), NameFor("cos")
	if a != b || !strings.HasPrefix(a, "gb-cos-") {
		t.Fatalf("unexpected name %q", a)
	}
}

func TestProvisionCreatesBootstrapsAndReuses(t *testing.T) {
	api := newFakeFlooAPI()
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	c := NewClient("floo_test")
	c.API = srv.URL
	ctx := context.Background()
	res, err := c.Provision(ctx, "cos", "Chief of Staff")
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	if res.Reused || res.MachineName != NameFor("cos") || api.sandboxes[res.SandboxID]["name"] != NameFor("cos") {
		t.Fatalf("unexpected provision result %+v", res)
	}
	boot := strings.Join(api.commands, "\n")
	if !strings.Contains(boot, box.RemoteCuaExecutable) || !strings.Contains(boot, "sha256sum -c -") {
		t.Fatalf("bootstrap must install the pinned driver, got %s", boot)
	}
	if strings.Contains(boot, "Chief of Staff") {
		t.Fatalf("display name must reach the sandbox only base64-encoded")
	}
	again, err := c.Provision(ctx, "cos", "Chief of Staff")
	if err != nil || !again.Reused || again.SandboxID != res.SandboxID {
		t.Fatalf("second provision must reuse: %+v %v", again, err)
	}
}

func TestExecWakesPausedSandbox(t *testing.T) {
	api := newFakeFlooAPI()
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	c := NewClient("floo_test")
	c.API = srv.URL
	ctx := context.Background()
	res, err := c.Provision(ctx, "cos", "CoS")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Sleep(ctx, "cos"); err != nil {
		t.Fatal(err)
	}
	if api.sandboxes[res.SandboxID]["state"] != "paused" {
		t.Fatalf("sleep must pause")
	}
	_, err = c.Run(ctx, res.SandboxID, "echo hi", 5*time.Second)
	var nr *NotRunningError
	if !errors.As(err, &nr) {
		t.Fatalf("paused sandbox must answer NotRunningError, got %v", err)
	}
	out, err := c.Exec(ctx, "cos", "echo hi")
	if err != nil || !out.OK {
		t.Fatalf("exec must wake the sandbox first: %v %+v", err, out)
	}
	last := api.commands[len(api.commands)-1]
	if !strings.HasPrefix(last, "exec env -i") || !strings.Contains(last, "'echo hi'") {
		t.Fatalf("bot commands must run in the isolated env: %s", last)
	}
}

func TestVerifyKeyRejectsBadKey(t *testing.T) {
	api := newFakeFlooAPI()
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	if err := VerifyKey(context.Background(), srv.URL, "floo_test"); err != nil {
		t.Fatalf("good key must verify: %v", err)
	}
	if err := VerifyKey(context.Background(), srv.URL, "wrong"); err == nil {
		t.Fatalf("bad key must not verify")
	}
}
