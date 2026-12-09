// Package floo rents a bot its cloud computer from Floo: one isolated
// sandbox per bot, reached only through the Floo API's command endpoint.
// A Floo sandbox keeps its files, env, and id between machines; a
// micro-VM attaches while a command runs and lets go once the sandbox
// goes idle, and Stop pauses the sandbox while its files survive.
//
// Modeled on internal/computer/box (the ascii.dev Box backend): same
// client shape, same per-bot naming, same lifecycle verbs, so the broker
// can offer Floo wherever it offers Box by selecting
// cloudBackend: "floo". The shared desktop bootstrap, screenshot, and
// command-isolation shell strings are reused from the box package
// unchanged, so the desktop the model drives is identical on both
// backends.
//
// The REST paths below follow the Floo sandbox model published in the
// floo-sandbox Python SDK (PyPI): sandboxes are created with a name and
// a timeout, run commands, and can be paused, resumed, and terminated.
// The SDK speaks to Floo through a host-mediated wire protocol rather
// than this REST surface, so the exact HTTP paths and response fields
// here need one live-key verification pass before this backend is
// enabled by default. See the PR description for what is modeled and
// what is verified.
package floo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// DefaultAPI is the provider endpoint; tests point it at a stub.
const DefaultAPI = "https://api.getfloo.com/sandbox/v1"

// KeyEnv is the environment variable the Floo API key is read from,
// matching the FLOO_KEY convention used by Floo's MCP server.
const KeyEnv = "FLOO_KEY"

var readyStates = map[string]bool{"idle": true, "ready": true, "running": true}

// Sandbox is the provider's view of one machine.
type Sandbox struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	State string `json:"state"`
}

// Ready reports whether commands will run right now.
func (s Sandbox) Ready() bool { return readyStates[s.State] }

// CommandResult is one synchronous shell run in the sandbox.
type CommandResult struct {
	OK       bool
	ExitCode *int
	Stdout   string
	Stderr   string
}

// Client talks to the Floo API for one account.
type Client struct {
	API  string
	Key  string
	HTTP *http.Client

	mu  sync.Mutex
	ids map[string]string // bot slug -> sandbox id
}

// NewClient returns a client for an API key.
func NewClient(key string) *Client {
	return &Client{API: DefaultAPI, Key: key, HTTP: &http.Client{Timeout: 150 * time.Second}}
}

// NewClientFromEnv returns a client keyed from the FLOO_KEY environment
// variable, the same variable Floo's MCP server reads.
func NewClientFromEnv() *Client {
	return NewClient(strings.TrimSpace(os.Getenv(KeyEnv)))
}

// Configured reports whether an API key is present.
func (c *Client) Configured() bool { return c != nil && strings.TrimSpace(c.Key) != "" }

func (c *Client) do(ctx context.Context, method, path string, body any, timeout time.Duration) (int, map[string]any, error) {
	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(payload)
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, method, c.API+path, reader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.HTTP.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(io.LimitReader(res.Body, 32<<20)).Decode(&out)
	return res.StatusCode, out, nil
}

func ok(status int, body map[string]any) bool {
	if status < 200 || status >= 300 {
		return false
	}
	if v, present := body["ok"]; present {
		if b, isBool := v.(bool); isBool && !b {
			return false
		}
	}
	return true
}

func sandboxFrom(body map[string]any) *Sandbox {
	raw, _ := body["sandbox"].(map[string]any)
	if raw == nil {
		return nil
	}
	s := &Sandbox{}
	s.ID, _ = raw["id"].(string)
	s.Name, _ = raw["name"].(string)
	s.State, _ = raw["state"].(string)
	if s.ID == "" {
		return nil
	}
	return s
}

// NameFor is the deterministic per-bot sandbox name; the digest suffix
// prevents truncated-slug collisions. Identical to box.NameFor so a bot
// keeps the same machine name on either backend.
func NameFor(slug string) string {
	digest := sha256.Sum256([]byte(slug))
	hash := hex.EncodeToString(digest[:])[:6]
	clean := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			return r
		}
		return -1
	}, strings.ToLower(slug))
	if len(clean) > 8 {
		clean = clean[:8]
	}
	return "gb-" + clean + "-" + hash
}

// Find resolves the bot's sandbox. Listing is the most expensive call on
// any hot path, so the id is cached once known and re-listed only when a
// direct read fails.
func (c *Client) Find(ctx context.Context, slug string) (*Sandbox, error) {
	c.mu.Lock()
	cached := c.ids[slug]
	c.mu.Unlock()
	if cached != "" {
		status, body, err := c.do(ctx, http.MethodGet, "/sandboxes/"+cached, nil, 20*time.Second)
		if err == nil && ok(status, body) {
			if s := sandboxFrom(body); s != nil && s.State != "error" {
				return s, nil
			}
		}
		c.mu.Lock()
		delete(c.ids, slug)
		c.mu.Unlock()
	}
	status, body, err := c.do(ctx, http.MethodGet, "/sandboxes", nil, 30*time.Second)
	if err != nil {
		return nil, err
	}
	if !ok(status, body) {
		return nil, fmt.Errorf("%s", ErrorMessage(status, "sandbox list", body))
	}
	name := NameFor(slug)
	sandboxes, _ := body["sandboxes"].([]any)
	for _, raw := range sandboxes {
		m, _ := raw.(map[string]any)
		if m == nil {
			continue
		}
		if s := sandboxFrom(map[string]any{"sandbox": m}); s != nil && s.Name == name && s.State != "error" {
			c.mu.Lock()
			if c.ids == nil {
				c.ids = map[string]string{}
			}
			c.ids[slug] = s.ID
			c.mu.Unlock()
			return s, nil
		}
	}
	return nil, nil
}

// WaitReady polls until the sandbox runs, nudging a paused sandbox to
// resume.
func (c *Client) WaitReady(ctx context.Context, sandboxID string, budget time.Duration) (*Sandbox, error) {
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) {
		status, body, err := c.do(ctx, http.MethodGet, "/sandboxes/"+sandboxID, nil, 20*time.Second)
		if err != nil {
			return nil, err
		}
		s := sandboxFrom(body)
		if ok(status, body) && s != nil {
			if s.Ready() {
				return s, nil
			}
			if s.State == "error" {
				return s, fmt.Errorf("the sandbox is in an error state")
			}
			if s.State == "paused" || s.State == "stopped" {
				_, _, _ = c.do(ctx, http.MethodPost, "/sandboxes/"+sandboxID+"/resume", nil, 30*time.Second)
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2500 * time.Millisecond):
		}
	}
	return nil, fmt.Errorf("the sandbox did not become ready within %s", budget)
}

// Run executes a shell command synchronously in the sandbox.
func (c *Client) Run(ctx context.Context, sandboxID, command string, timeout time.Duration) (CommandResult, error) {
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	status, body, err := c.do(ctx, http.MethodPost, "/sandboxes/"+sandboxID+"/commands", map[string]any{"command": command}, timeout)
	if err != nil {
		return CommandResult{}, err
	}
	res := CommandResult{}
	if code, isNum := body["exitCode"].(float64); isNum {
		v := int(code)
		res.ExitCode = &v
	}
	res.Stdout, _ = body["stdout"].(string)
	res.Stderr, _ = body["stderr"].(string)
	res.OK = status >= 200 && status < 300 && res.ExitCode != nil && *res.ExitCode == 0
	if !res.OK && res.Stderr == "" {
		if msg, isStr := body["message"].(string); isStr {
			res.Stderr = msg
		} else if status >= 300 {
			res.Stderr = fmt.Sprintf("HTTP %d", status)
		}
	}
	if status == http.StatusConflict {
		return res, &NotRunningError{Code: errorCode(body)}
	}
	return res, nil
}

// NotRunningError is the provider's 409 for a paused or starting sandbox.
type NotRunningError struct{ Code string }

func (e *NotRunningError) Error() string { return "the sandbox is not running (" + e.Code + ")" }

func errorCode(body map[string]any) string {
	if code, isStr := body["code"].(string); isStr {
		return code
	}
	if e, isMap := body["error"].(map[string]any); isMap {
		if code, isStr := e["code"].(string); isStr {
			return code
		}
	}
	return ""
}

// ErrorMessage turns a provider refusal into something a person can act
// on, preferring the provider's own wording.
func ErrorMessage(status int, what string, body map[string]any) string {
	theirs := ""
	if msg, isStr := body["message"].(string); isStr {
		theirs = strings.TrimSpace(msg)
	}
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return "your Floo key was rejected — open Settings and paste a current Floo API key (the FLOO_KEY value)"
	case http.StatusTooManyRequests:
		return firstNonEmpty(theirs, "Floo is rate-limiting this account — wait a minute and try again")
	}
	if theirs != "" {
		return what + " failed: " + theirs
	}
	return fmt.Sprintf("%s failed (%d)", what, status)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// VerifyKey asks the provider whether a key is real before it is saved.
func VerifyKey(ctx context.Context, api, key string) error {
	c := &Client{API: api, Key: key, HTTP: &http.Client{Timeout: 20 * time.Second}}
	status, _, err := c.do(ctx, http.MethodGet, "/sandboxes", nil, 20*time.Second)
	if err != nil {
		return fmt.Errorf("couldn't reach Floo to check that key — check your connection and retry")
	}
	switch {
	case status >= 200 && status < 300:
		return nil
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return fmt.Errorf("Floo rejected that key — it may have been revoked or expired")
	}
	return fmt.Errorf("Floo returned %d for that key — try again in a moment", status)
}

// Create makes a fresh sandbox under its deterministic per-bot name.
// Floo's sandbox create takes the name up front (the floo-sandbox SDK's
// Sandbox.create(name=...)), so there is no rename step like Box needs.
func (c *Client) Create(ctx context.Context, name string) (*Sandbox, error) {
	status, body, err := c.do(ctx, http.MethodPost, "/sandboxes", map[string]any{"name": name}, 60*time.Second)
	if err != nil {
		return nil, err
	}
	if !ok(status, body) {
		return nil, fmt.Errorf("%s", ErrorMessage(status, "sandbox create", body))
	}
	s := sandboxFrom(body)
	if s == nil {
		return nil, fmt.Errorf("sandbox create returned no sandbox")
	}
	return s, nil
}

// Delete removes a sandbox entirely; used only to roll back a failed
// create.
func (c *Client) Delete(ctx context.Context, sandboxID string) error {
	status, body, err := c.do(ctx, http.MethodDelete, "/sandboxes/"+sandboxID, nil, 30*time.Second)
	if err != nil {
		return err
	}
	if !ok(status, body) {
		return fmt.Errorf("%s", ErrorMessage(status, "sandbox delete", body))
	}
	return nil
}

// Stop pauses the sandbox: the machine ends, its files and id survive.
func (c *Client) Stop(ctx context.Context, sandboxID string) error {
	_, _, err := c.do(ctx, http.MethodPost, "/sandboxes/"+sandboxID+"/stop", nil, 30*time.Second)
	return err
}

// Remember caches a slug's sandbox id after a create.
func (c *Client) Remember(slug, sandboxID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ids == nil {
		c.ids = map[string]string{}
	}
	c.ids[slug] = sandboxID
}

// Forget drops the cached id.
func (c *Client) Forget(slug string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.ids, slug)
}
