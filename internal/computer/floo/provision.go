package floo

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nex-crm/wuphf/internal/computer/box"
)

// ProvisionResult is what the panel learns after a provision. There is
// no JoinURL: Floo sandboxes expose tunnels to individual ports rather
// than a provider desktop page, so the live viewer for this backend is
// wired separately once the tunnel surface is verified with a live key.
type ProvisionResult struct {
	SandboxID   string `json:"sandbox_id"`
	MachineName string `json:"machine_name"`
	Reused      bool   `json:"reused"`
	State       string `json:"state"`
}

// Provision finds or creates the bot's persistent sandbox, waits for
// ready, and runs the same idempotent desktop bootstrap the Box backend
// runs, so the Cua driver surface is identical on both backends.
func (c *Client) Provision(ctx context.Context, slug, botName string) (*ProvisionResult, error) {
	if !c.Configured() {
		return nil, fmt.Errorf("cloud computers on Floo need a Floo API key (%s) in Settings", KeyEnv)
	}
	name := NameFor(slug)
	s, err := c.Find(ctx, slug)
	if err != nil {
		return nil, err
	}
	created := false
	if s == nil {
		s, err = c.Create(ctx, name)
		if err != nil {
			return nil, err
		}
		created = true
		c.Remember(slug, s.ID)
	}
	ready, err := c.WaitReady(ctx, s.ID, 90*time.Second)
	if err != nil {
		if created {
			c.rollback(ctx, slug, s.ID)
		}
		return nil, fmt.Errorf("sandbox did not become ready: %w", err)
	}
	var boot CommandResult
	for attempt := 0; attempt < 5; attempt++ {
		boot, err = c.Run(ctx, s.ID, box.BootstrapCommand(botName), 120*time.Second)
		if err == nil && (boot.OK || boot.ExitCode != nil) {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	if !boot.OK {
		detail := strings.TrimSpace(boot.Stderr)
		if detail == "" && boot.ExitCode != nil {
			detail = fmt.Sprintf("exit %d", *boot.ExitCode)
		}
		if created {
			c.rollback(ctx, slug, s.ID)
		}
		return nil, fmt.Errorf("sandbox setup failed: %s", firstNonEmpty(detail, "no response"))
	}
	return &ProvisionResult{SandboxID: s.ID, MachineName: name, Reused: !created, State: ready.State}, nil
}

func (c *Client) rollback(ctx context.Context, slug, sandboxID string) {
	_ = c.Delete(ctx, sandboxID)
	c.Forget(slug)
}

// Join wakes the sandbox and reattaches the driver daemon. It returns
// the sandbox state; unlike Box there is no fresh desktop URL to mint.
func (c *Client) Join(ctx context.Context, slug string) (string, error) {
	s, err := c.Find(ctx, slug)
	if err != nil {
		return "", err
	}
	if s == nil {
		return "", fmt.Errorf("no computer yet — provision it first")
	}
	ready, err := c.WaitReady(ctx, s.ID, 90*time.Second)
	if err != nil {
		return "", fmt.Errorf("the sandbox did not wake in time")
	}
	_, _ = c.Run(ctx, s.ID, box.EnsureCuaCommand(), 15*time.Second)
	return ready.State, nil
}

// Sleep pauses the sandbox after asking Chrome to flush, so the bot's
// files and logins survive to the next wake.
func (c *Client) Sleep(ctx context.Context, slug string) error {
	s, err := c.Find(ctx, slug)
	if err != nil {
		return err
	}
	if s == nil {
		return fmt.Errorf("no computer for this bot")
	}
	_, _ = c.Run(ctx, s.ID, box.QuiesceBrowserCommand(), 5*time.Second)
	return c.Stop(ctx, s.ID)
}

// Exec runs an owner-scoped console command in the same isolated env
// the Box backend uses, so the two boundaries cannot drift.
func (c *Client) Exec(ctx context.Context, slug, command string) (CommandResult, error) {
	if len(command) > box.MaxCommandLength {
		return CommandResult{}, fmt.Errorf("command is too long (maximum %d characters)", box.MaxCommandLength)
	}
	s, err := c.Find(ctx, slug)
	if err != nil {
		return CommandResult{}, err
	}
	if s == nil {
		return CommandResult{}, fmt.Errorf("no computer for this bot yet")
	}
	if _, err := c.WaitReady(ctx, s.ID, 60*time.Second); err != nil {
		return CommandResult{}, fmt.Errorf("sandbox did not wake")
	}
	res, err := c.Run(ctx, s.ID, box.IsolatedCommand(command), 120*time.Second)
	if err != nil {
		return res, err
	}
	res.Stdout = tail(res.Stdout, 4000)
	res.Stderr = tail(res.Stderr, 2000)
	return res, nil
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}
