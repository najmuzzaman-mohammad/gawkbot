package team

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/nex-crm/wuphf/internal/config"
	"github.com/nex-crm/wuphf/internal/gitexec"
	"github.com/nex-crm/wuphf/internal/provider"
)

var (
	headlessClaudeLookPath       = exec.LookPath
	headlessClaudeCommandContext = exec.CommandContext
)

func (l *Launcher) runHeadlessClaudeTurn(ctx context.Context, slug string, notification string, channel ...string) error {
	if _, err := headlessClaudeLookPath("claude"); err != nil {
		return fmt.Errorf("claude not found: %w", err)
	}
	if l == nil || l.broker == nil {
		return fmt.Errorf("broker is not running")
	}

	// The bot's computer, when it has one: wake it, claim it for this turn,
	// and mount it as the "computer" MCP server. A bot without one runs
	// exactly as before.
	mount := l.mountComputerForTurn(ctx, slug)
	defer l.releaseComputerForTurn(mount)

	// Per-bot MCP scoping: give each bot only the MCP servers it needs.
	botMCP := l.mcpConfig
	if path, err := l.ensureBotMCPConfigWith(slug, mount.mcpServers()); err == nil {
		botMCP = path
	}

	// The system prompt is the office playbook plus this turn's computer
	// hint. Inlined as --append-system-prompt it is one CreateProcess
	// argument, and Windows rejects the spawn with "The filename or
	// extension is too long" (error 206) once the command line passes
	// 32,767 characters. The interactive pane already writes the same
	// text to a file; the headless turn has to as well.
	promptPath, err := l.writeHeadlessPromptFile(slug, l.buildPrompt(slug)+mount.promptHint())
	if err != nil {
		return fmt.Errorf("write claude prompt file: %w", err)
	}
	args := []string{
		"--model", l.headlessClaudeModel(ctx, slug),
		"--print", "-",
		"--output-format", "stream-json",
		"--verbose",
		"--max-turns", l.headlessClaudeMaxTurns(slug, notification),
		"--disable-slash-commands",
		"--setting-sources", "user",
		"--append-system-prompt-file", promptPath,
		"--mcp-config", botMCP,
		"--strict-mcp-config",
		// NOTE: tried --disallowedTools ToolSearch to block the
		// deferred-tools reminder loop. claude-code requires ToolSearch
		// when MCP tools are deferred; the bot exited with SIGTERM
		// after ~23s and zero events. Reverted. The prompt's TOOL
		// HYGIENE block continues to instruct the model to ignore the
		// reminder and call MCP tools directly; we accept the soft
		// failure mode (~30s tax on first turn) over the hard one
		// (bot dies before producing any output).
	}
	args = append(args, strings.Fields(l.resolvePermissionFlags(ctx, slug))...)

	// Per-task reasoning effort: when the active task carries a composer-set
	// effort that claude accepts, pass it as `--effort <level>`. Empty/unknown
	// normalises away so the CLI keeps its default (high).
	if effort := normalizeClaudeEffort(l.activeTaskEffort(ctx, slug)); effort != "" {
		args = append(args, "--effort", effort)
	}

	// Workspace isolation: coding bots get their own git worktree. Resolve the
	// worktree for THIS turn's task (via ctx) so a parallel instance writes its
	// own per-task worktree instead of whichever in_progress task is first.
	worktreeDir := ""
	if codingBotSlugs[slug] && l.broker != nil {
		if task := l.turnTaskForCtx(ctx, slug); task != nil && strings.TrimSpace(task.ID) != "" {
			if wPath, _, err := prepareTaskWorktree(task.ID); err == nil {
				worktreeDir = wPath
			}
		}
	}
	if worktreeDir == "" {
		// Non-coding bots (CEO included) still honor an assigned
		// local_worktree path on this turn's task.
		worktreeDir = strings.TrimSpace(l.headlessTaskWorkspaceDir(slug, headlessTurnTaskID(ctx)))
	}

	cmd := headlessClaudeCommandContext(ctx, "claude", args...)
	if worktreeDir != "" {
		cmd.Dir = worktreeDir
	} else {
		// V3-N5: a turn without a task worktree (chat turns, office-mode
		// task turns) runs in the bot's scratch dir inside the office
		// runtime home — NEVER the broker process launch cwd. The v3 live
		// run had the CEO writing landing/index.html into (and later
		// `git checkout`-destroying it inside) the founder's host repo.
		cmd.Dir = botScratchDir(slug)
	}
	configureHeadlessProcess(cmd)
	env := l.buildHeadlessClaudeEnv(slug)
	if worktreeDir != "" {
		env = append(env, "WUPHF_WORKTREE_PATH="+worktreeDir)
	}
	env = append(env, mount.envPairs()...)
	cmd.Env = env

	// Enrich the notification with memory-backend context. Use a 2s deadline so a
	// slow or unreachable memory backend never holds up the bot turn.
	//
	// The memory brief can contain attacker-controlled data (email bodies, CRM
	// notes, calendar entries, etc.), so it is appended AFTER the operator's
	// notification and wrapped in an explicitly untrusted fence. Putting
	// attacker data before the operator's instructions is a known prompt-
	// injection vector; last-message anchoring is where the bot's attention
	// lands, so the operator's notification stays first.
	memoryCtx, memoryCancel := context.WithTimeout(ctx, 2*time.Second)
	brief := fetchScopedMemoryBrief(memoryCtx, slug, notification, l.broker)
	memoryCancel()
	stdinPayload := composeHeadlessStdinPayload(withAppAskPreface(notification), brief)
	cmd.Stdin = strings.NewReader(stdinPayload)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("attach claude stdout: %w", err)
	}

	// Pipe raw stdout to the bot stream for the web UI's live output pane.
	var botStream *botStreamBuffer
	taskID := l.turnTaskIDForCtx(ctx, slug)
	if l.broker != nil {
		botStream = l.broker.BotStream(slug)
	}
	pr, pw := io.Pipe()
	teedStdout := io.TeeReader(stdout, pw)
	// Reader-based drain: an oversized provider line that exceeds any fixed
	// scanner buffer must not stop the loop, since stopping leaves the tee
	// pipe undrained and wedges cmd.Wait() on backpressure. Mirrors the
	// pattern used by the codex runner tee. See provider.DrainStreamLines
	// for the underlying contract.
	go func() {
		_ = provider.DrainStreamLines(pr, func(chunk string) {
			if botStream != nil && chunk != "" {
				botStream.PushTask(taskID, chunk)
			}
		})
	}()

	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		return err
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			terminateHeadlessProcess(cmd)
			_ = stdout.Close()
			_ = pw.CloseWithError(ctx.Err())
		case <-done:
		}
	}()

	startedAt := time.Now()
	metrics := headlessProgressMetrics{
		TotalMs:      -1,
		FirstEventMs: -1,
		FirstTextMs:  -1,
		FirstToolMs:  -1,
	}
	l.updateHeadlessProgress(slug, "active", "thinking", "reviewing work packet", metrics)

	// Live-chat relay streams the bot's user-facing `text` output to the
	// channel as it's generated, so a long turn doesn't sit silent until the
	// final summary. Claude's `thinking` blocks are intentionally not piped:
	// those are private chain-of-thought, not "items that concern the user
	// and other bots". The model's `text` output is what the bot has
	// chosen to surface, and the relay's sentence/paragraph flush boundaries
	// keep the channel from being flooded with mid-token chunks.
	target := firstNonEmpty(channel...)
	relay := newHeadlessLiveChatRelay(l, slug, target, notification, func(line string) {
		appendHeadlessClaudeLog(slug, line)
	})
	// Defer the flush so error/parseErr exit paths still surface the
	// trailing buffered sentence. The explicit Flush before the final
	// post stays — once the buffer is empty, the deferred call is a
	// no-op.
	defer relay.Flush()

	var firstEventAt time.Time
	var firstTextAt time.Time
	var firstToolAt time.Time
	textStarted := false
	turnID := newHeadlessTurnID()
	var turnToolNames []string
	var turnTextLen int
	// Plan posture (task in LifecycleStatePlanning): the bot runs read-only
	// and delivers its plan via the ExitPlanMode tool call, which we harvest
	// here so it can be surfaced to the human for plan approval.
	planning := l.resolveTurnPosture(ctx, slug) == posturePlan
	var planArtifact string

	result, parseErr := provider.ReadClaudeJSONStream(teedStdout, func(event provider.ClaudeStreamEvent) {
		if firstEventAt.IsZero() {
			firstEventAt = time.Now()
			metrics.FirstEventMs = durationMillis(startedAt, firstEventAt)
		}
		switch event.Type {
		case "thinking":
			l.updateHeadlessProgress(slug, "active", "thinking", "planning next step", metrics)
		case "text":
			if firstTextAt.IsZero() && strings.TrimSpace(event.Text) != "" {
				firstTextAt = time.Now()
				metrics.FirstTextMs = durationMillis(startedAt, firstTextAt)
			}
			if !textStarted && strings.TrimSpace(event.Text) != "" {
				textStarted = true
				l.updateHeadlessProgress(slug, "active", "text", "drafting response", metrics)
			}
			relay.OnText(event.Text)
			turnTextLen += len(event.Text)
			emitHeadlessText(botStream, turnID, HeadlessProviderClaude, slug, taskID, event.Text, "claude.text")
		case "tool_use":
			relay.Flush()
			if firstToolAt.IsZero() {
				firstToolAt = time.Now()
				metrics.FirstToolMs = durationMillis(startedAt, firstToolAt)
			}
			appendHeadlessClaudeLog(slug, fmt.Sprintf("tool_use: %s %s", event.ToolName, truncate(event.ToolInput, 120)))
			if isComputerTool(event.ToolName) {
				// The bot is acting on its screen: refresh the preview once
				// the action has landed. tool_result carries no tool name.
				l.pokeComputer(slug)
			}
			l.updateHeadlessProgress(slug, "active", "tool_use", fmt.Sprintf("running %s", strings.TrimSpace(event.ToolName)), metrics)
			if planning && isExitPlanModeTool(event.ToolName) {
				if plan := extractClaudePlanArtifact(event.ToolInput); plan != "" {
					planArtifact = plan
				}
			}
			// Record the domain token (proxy action_id unwrapped) for the
			// detection substrate; the live tool_use event below keeps the true
			// tool name for the UI. See manifestToolToken (workflow_detect.go).
			turnToolNames = append(turnToolNames, manifestToolToken(event.ToolName, event.ToolInput))
			emitHeadlessToolUse(botStream, turnID, HeadlessProviderClaude, slug, taskID, event.ToolName, event.ToolInput, "claude.tool_use")
		case "tool_result":
			appendHeadlessClaudeLog(slug, "tool_result: "+truncate(event.Text, 140))
			l.updateHeadlessProgress(slug, "active", "tool_result", progressDetail(event.Text, 140), metrics)
			emitHeadlessToolResult(botStream, turnID, HeadlessProviderClaude, slug, taskID, event.ToolName, event.Text, "claude.tool_result")
		case "error":
			appendHeadlessClaudeLog(slug, "stream_error: "+event.Detail)
			l.updateHeadlessProgress(slug, "error", "error", truncate(event.Detail, 180), metrics)
		}
	})
	_ = pw.Close() // signal scanner goroutine that stream is done (io.PipeWriter.Close always returns nil)
	if err := cmd.Wait(); err != nil {
		detail := strings.TrimSpace(firstNonEmpty(result.LastError, strings.TrimSpace(stderr.String()), err.Error()))
		metrics.TotalMs = time.Since(startedAt).Milliseconds()
		appendHeadlessClaudeLatency(slug, fmt.Sprintf("status=error total_ms=%d first_event_ms=%d first_text_ms=%d first_tool_ms=%d detail=%q",
			metrics.TotalMs,
			durationMillis(startedAt, firstEventAt),
			durationMillis(startedAt, firstTextAt),
			durationMillis(startedAt, firstToolAt),
			detail,
		))
		l.updateHeadlessProgress(slug, "error", "error", truncate(detail, 180), metrics)
		emitHeadlessTerminalWithTurn(botStream, turnID, HeadlessProviderClaude, slug, taskID, "", detail, metrics, claudeUsageToTokenUsage(result.Usage))
		emitHeadlessManifest(botStream, turnID, HeadlessProviderClaude, slug, taskID, detail, turnToolNames, turnTextLen, metrics, claudeUsageToTokenUsage(result.Usage))
		return fmt.Errorf("%w: %s", err, detail)
	}
	if parseErr != nil {
		metrics.TotalMs = time.Since(startedAt).Milliseconds()
		appendHeadlessClaudeLatency(slug, fmt.Sprintf("status=error total_ms=%d first_event_ms=%d first_text_ms=%d first_tool_ms=%d detail=%q",
			metrics.TotalMs,
			durationMillis(startedAt, firstEventAt),
			durationMillis(startedAt, firstTextAt),
			durationMillis(startedAt, firstToolAt),
			parseErr.Error(),
		))
		l.updateHeadlessProgress(slug, "error", "error", truncate(parseErr.Error(), 180), metrics)
		emitHeadlessTerminalWithTurn(botStream, turnID, HeadlessProviderClaude, slug, taskID, "", parseErr.Error(), metrics, claudeUsageToTokenUsage(result.Usage))
		emitHeadlessManifest(botStream, turnID, HeadlessProviderClaude, slug, taskID, parseErr.Error(), turnToolNames, turnTextLen, metrics, claudeUsageToTokenUsage(result.Usage))
		return parseErr
	}

	metrics.TotalMs = time.Since(startedAt).Milliseconds()
	appendHeadlessClaudeLatency(slug, fmt.Sprintf("status=ok total_ms=%d first_event_ms=%d first_text_ms=%d first_tool_ms=%d final_chars=%d",
		metrics.TotalMs,
		durationMillis(startedAt, firstEventAt),
		durationMillis(startedAt, firstTextAt),
		durationMillis(startedAt, firstToolAt),
		len(strings.TrimSpace(result.FinalMessage)),
	))
	summary := strings.TrimSpace(formatHeadlessLatencySummary(metrics))
	if summary == "" {
		summary = "reply ready"
	} else {
		summary = "reply ready · " + summary
	}
	l.updateHeadlessProgress(slug, "idle", "idle", summary, metrics)
	emitHeadlessTerminalWithTurn(botStream, turnID, HeadlessProviderClaude, slug, taskID, summary, "", metrics, claudeUsageToTokenUsage(result.Usage))
	emitHeadlessManifest(botStream, turnID, HeadlessProviderClaude, slug, taskID, "", turnToolNames, turnTextLen, metrics, claudeUsageToTokenUsage(result.Usage))
	if l.broker != nil {
		l.broker.RecordBotUsage(slug, l.headlessClaudeModel(ctx, slug), result.Usage)
	}
	relay.Flush()
	finalText := strings.TrimSpace(result.FinalMessage)
	if planning && planArtifact != "" {
		// Surface the plan as its own stream card, and use it as the channel
		// summary the human reviews: under plan mode Claude delivers the plan
		// via ExitPlanMode (a tool call), so result.FinalMessage is usually
		// empty and the plan would otherwise sit only in the raw tool stream.
		emitHeadlessPlan(botStream, turnID, HeadlessProviderClaude, slug, taskID, planArtifact)
		if finalText == "" {
			finalText = planArtifact
		}
	}
	if finalText != "" {
		appendHeadlessClaudeLog(slug, "result: "+finalText)
		msg, posted, err := l.postHeadlessFinalMessageIfSilent(slug, target, notification, finalText, startedAt)
		if err != nil {
			appendHeadlessClaudeLog(slug, "fallback-post-error: "+err.Error())
		} else if posted {
			appendHeadlessClaudeLog(slug, fmt.Sprintf("fallback-post: posted final output to #%s as %s", msg.Channel, msg.ID))
		}
	}
	// A planning turn that produced a plan stops to await human approval — raise
	// the plan-approval human_interview (idempotent) so execution only starts
	// after the human says yes.
	if planning {
		l.raisePlanApprovalAfterTurn(taskID, slug, firstNonEmpty(planArtifact, finalText))
	}
	return nil
}

func (l *Launcher) headlessClaudeModel(ctx context.Context, slug string) string {
	// Per-bot override wins: when the user picks a specific model in the
	// BotProfilePanel runtime section (or BotWizard), that's the
	// model the next dispatch must use. Without this check the picker
	// silently rewrote ProviderBinding.Model but every turn still ran
	// against the hardcoded default — the user-visible symptom was
	// "I picked a different model and nothing changed."
	//
	// The per-bot binding is only consulted when its kind is also
	// claude-code: if a user moved the bot to codex with model=gpt-4o,
	// we must not feed gpt-4o to claude on a later switch back. The
	// runtime-switch flow clears the binding entirely on kind change
	// (see BotProfilePanel save path), so the most common edge cases
	// are already prevented at the source, but the kind check here is
	// belt-and-suspenders.
	// Per-task model wins over the bot binding (the model lives on the task,
	// not the bot). Only when the task's provider is claude-code.
	if model := l.taskModelForKind(ctx, slug, provider.KindClaudeCode); model != "" {
		return model
	}
	if l != nil && l.broker != nil {
		binding := l.broker.MemberProviderBinding(slug)
		if binding.Kind == "claude-code" {
			if model := strings.TrimSpace(binding.Model); model != "" {
				return model
			}
		}
	}
	// Anthropic family default (verified 2026-05-29). The lead falls back
	// to the top opus tier when --opus-ceo is on; everyone else gets the
	// best-balanced sonnet. claude-opus-4-6 (the previous default here)
	// is still available but no longer the recommended pick — see
	// https://platform.claude.com/docs/en/docs/about-claude/models.
	if l.opusCEO && slug == l.targeter().LeadSlug() {
		return defaultClaudeLeadModel
	}
	return defaultClaudeModel
}

// headlessClaudeMaxTurns returns the turn budget for a bot. The CEO routes
// untagged and DM messages, which typically requires looking up tasks, channel
// members, and posting an assignment — easily more than 5 turns. Specialists
// get a smaller budget since they focus on a single task.
//
// The budget is fixed when the process launches, before the agent has done
// anything, so "is this a build?" must be answerable from what is known at
// launch: an open app build task the agent already owns, or an incoming
// message that asks for an app.
func (l *Launcher) headlessClaudeMaxTurns(slug string, notification string) string {
	if slug == l.targeter().LeadSlug() {
		return "30"
	}
	// The App Builder's single "task" is a multi-step BUILD — copy the scaffold,
	// write several files, bun install, run the verify gate, fix, then publish —
	// which blows past a chat specialist's budget. Observed: it hit the 15-turn
	// cap mid-build, before register_app. Give it real build headroom.
	if strings.EqualFold(strings.TrimSpace(slug), appBuilderSlug) {
		return "60"
	}
	// App building is a system skill every agent carries, so any agent can
	// be mid-build. A human eval watched the GTM Lead scaffold, write the
	// app, and die on "Reached maximum number of turns (15)" at the build
	// gate. An agent that owns an open app build gets the same headroom.
	if l.broker != nil && l.broker.ownsOpenAppBuild(slug) {
		return "60"
	}
	// The task is created DURING the turn, so on the first build turn the
	// only signal is the ask itself. (A Designer published its app and then
	// died on the 15-turn cap before telling the human, 2026-09-03.)
	if looksLikeAppBuildRequest(notification) {
		return "60"
	}
	return "15"
}

// appBuildRequestRe matches a human ask for an app ("build me a Pomodoro
// app", "create an app that tracks…", "make a unit converter app"). Kept
// loose on purpose: a false positive only raises a cap.
var appBuildRequestRe = regexp.MustCompile(`(?i)\b(?:build|create|make|ship)\b[^.\n]{0,120}\b(?:app|apps|application|micro-?app|internal tool)\b`)

func looksLikeAppBuildRequest(text string) bool {
	return appBuildRequestRe.MatchString(text)
}

// appAskPreface is prepended to the human's message when it asks for an
// app. The system prompt already carries the playbook, but a Codex bot
// still spent ten minutes reading the office source tree and never created
// the task (2026-09-03). This is the order of operations, in the message
// itself, where neither harness can skim past it.
const appAskPreface = "APP ASK — do these in order and nothing else first:\n" +
	"1. team_task action=create, title \"Build app: <short name>\", owner = you. Do this BEFORE reading any files.\n" +
	"2. The reply contains \"App workspace ready\" with an ABSOLUTE project path and an app id. cd to that path. Do not explore the office source tree, do not copy templates, do not build in /tmp.\n" +
	"3. Implement in src/ there, then `bun install && bun run verify`.\n" +
	"4. register_app(app_id=<that id>, html_path=<abs path to dist/index.html>, source_path=<abs project root>).\n" +
	"5. Tell the human it is live under Apps and complete the task.\n" +
	"Budget: about 20 tool calls. Narrate briefly between steps.\n\n"

// withAppAskPreface returns the notification with appAskPreface in front
// when it reads as an app ask, unchanged otherwise.
func withAppAskPreface(notification string) string {
	if !looksLikeAppBuildRequest(notification) {
		return notification
	}
	return appAskPreface + notification
}

// claudeUsageToTokenUsage adapts the provider-level ClaudeUsage record
// into the runner-agnostic envelope HeadlessEvent expects. Cost and
// cache-token fields are dropped: the wire shape only carries
// input/output for now, and adding more fields here would force a wire
// change for every runner.
func claudeUsageToTokenUsage(u provider.ClaudeUsage) *headlessTokenUsage {
	if u.InputTokens == 0 && u.OutputTokens == 0 {
		return nil
	}
	return &headlessTokenUsage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens}
}

func (l *Launcher) buildHeadlessClaudeEnv(slug string) []string {
	// gitexec.CleanEnv: a spawned claude bot will run
	// `git status/diff/commit` inside its sandbox. If wuphf inherited
	// GIT_DIR (e.g. launched from a git hook) every child `git` would
	// silently retarget the outer repo.
	env := gitexec.CleanEnv()
	env = append(env,
		"WUPHF_AGENT_SLUG="+slug,
		"WUPHF_BROKER_TOKEN="+l.broker.Token(),
		"WUPHF_BROKER_BASE_URL="+l.BrokerBaseURL(),
		"WUPHF_HEADLESS_PROVIDER=claude",
		"WUPHF_MEMORY_BACKEND="+config.ResolveMemoryBackend(""),
		"ANTHROPIC_PROMPT_CACHING=1",
	)
	if l.isOneOnOne() {
		env = append(env,
			"WUPHF_ONE_ON_ONE=1",
			"WUPHF_ONE_ON_ONE_AGENT="+l.oneOnOneBot(),
		)
	}
	if secret := strings.TrimSpace(config.ResolveOneSecret()); secret != "" {
		env = append(env, "ONE_SECRET="+secret)
	}
	if identity := strings.TrimSpace(config.ResolveOneIdentity()); identity != "" {
		env = append(env, "ONE_IDENTITY="+identity)
		if identityType := strings.TrimSpace(config.ResolveOneIdentityType()); identityType != "" {
			env = append(env, "ONE_IDENTITY_TYPE="+identityType)
		}
	}
	return env
}
