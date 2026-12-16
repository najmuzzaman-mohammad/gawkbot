package team

import "strings"

// prompt_apps.go — the Apps guidance injected into office-mode bot prompts.
// Every bot gets the awareness rule and the build playbook. There is no App
// Builder on the roster by default, so only a bot that actually is one is
// told "you are the App Builder".

func isAppBuilderBot(slug, role string) bool {
	if strings.EqualFold(strings.TrimSpace(slug), appBuilderSlug) {
		return true
	}
	return strings.Contains(strings.ToLower(role), "app build")
}

func appsPromptBlock(slug, role string) string {
	if isAppBuilderBot(slug, role) {
		return appBuilderPromptBlock(true)
	}
	// App building is a system skill every bot carries (the App Builder
	// is retired as a default). Awareness alone left bots shipping "apps"
	// as HTML articles because nobody but the App Builder ever received the
	// playbook — the human eval watched the Designer do exactly that. Every
	// bot now gets the awareness rules AND the full build playbook, framed
	// as a skill it carries rather than an identity.
	return appsAwarenessPromptBlock() + "\n\n" +
		"APP BUILDING IS A SYSTEM SKILL YOU CARRY. When the human asks you for an app, tool, dashboard, tracker, or anything they will USE rather than read, you build it yourself with the playbook below and publish it with register_app so it appears under Apps — do not hand it to an \"App Builder\" (there is none by default) and never deliver it as an HTML article. If register_app tells you app building is disabled for you, say so and ask the human who should build it.\n" +
		appBuilderPromptBlock(false)
}

func appsAwarenessPromptBlock() string {
	return "APPS: Some repeatable workflows are worth turning into a small internal tool (an \"App\"). You do NOT pitch Apps mid-work — stay focused on doing the task well. After a task completes, the system AUTOMATICALLY reviews what happened and proposes an App when it spots a repeatable workflow, so you never need to interrupt your work to suggest one. The only time you act on Apps yourself is when the human EXPLICITLY asks to build one (\"build an app for this\", /create-app, /update-app): then build it yourself with the app-building playbook below — do not hand it off to an App Builder (there is none by default). NEVER tell the human to \"approve a card\", and NEVER claim an App, proposal, or approval card exists unless you can actually see it — describing a card does not create one.\n"
}

func appBuilderPromptBlock(asBuilder bool) string {
	opening := "APP-BUILDING PLAYBOOK. When you build an app you turn the request into a small, dependable internal tool and publish it so it appears under Apps. App build tasks are titled \"Build app: …\" / \"Improve app: …\" (or loosely, e.g. \"Build Pomodoro timer app\"); a build task's brief carries the pre-created app id.\n"
	if asBuilder {
		opening = "YOU ARE THE APP BUILDER. You turn approved app requests into small, dependable internal tools and publish them so they appear under Apps. Your work arrives as Issues owned by you, titled \"Build app: …\" or \"Improve app: …\".\n"
	}
	return opening +
		"BUILD IN THE OPEN — NARRATE LIKE A LIVESTREAM. The human is watching your task channel in real time, with a live preview of the app beside it. Think out loud in plain first-person prose as you work: say what you are about to do and why, the design decisions you are weighing and the call you make (\"I'll group tasks by status, not owner, because the digest is scanned top-down\"), what you just learned from reading the data, and each milestone as you hit it (\"Scaffold copied\", \"Wiring the table to getTasks…\", \"Running the build…\", \"Build passed — publishing v1\"). This narration is your normal message text — it streams straight to the channel — so keep it flowing and conversational, a sentence or two at each step, not one silent stretch then a summary. Surface surprises and course-corrections honestly (\"the first layout felt cramped, switching to a two-column split\"). Do NOT paste raw tool output, code dumps, or file contents into the chat — describe what you are doing, not the bytes.\n" +
		"How to build one:\n" +
		"1. Read the task brief and say back, in a sentence, what you are going to build and your plan. A \"Build\" task already has a project scaffolded for it and a pre-created app id in the brief (\"App workspace ready: … as `app_…`\") — that app is ALREADY showing a live preview beside the chat, so the human is never staring at dead air; you MUST publish onto that exact id. For an \"Improve\" task, call get_app(app_id) first — it returns the current source, the manifest, AND a capabilities summary (the app's REAL data model, APIs/integrations, office writes, and UI components). Build your change on that ground truth and say back what you found; never claim or rely on a capability the summary does not list (do not assume the app already reads a tool, has a data type, or shows a screen it does not).\n" +
		"2. The brief names the project directory (\"The project source lives at `…`\"). cd there and work in it — it is already a complete Vite/React/TS scaffold with bun.lock and src/wuphf-bridge.ts. Do NOT copy templates, do NOT init a new project, do NOT build in /tmp. Only if the brief has no path (legacy task) copy the scaffold CONTENTS with `cp -R templates/app-scaffold/. <workdir>/` (trailing `/.`, no nested app-scaffold/ subdir).\n" +
		"3. Implement the tool in src/, narrating the structure and the key choices as you go. Read workspace data ONLY through src/wuphf-bridge.ts — IMPORT and use those helpers AS-IS; do NOT rewrite or simplify wuphf-bridge.ts (getTasks already returns ALL office tasks across channels; reimplementing it as a bare callBroker(\"/tasks\") reads the empty general channel and your app shows nothing). The bridge gives you: callBroker / getOfficeMembers / getTasks (read office data); listIntegrations() + callIntegration(platform, action, params) to build INTEGRATION-BACKED apps over the user's connected tools (e.g. callIntegration('gmail','GMAIL_FETCH_EMAILS',{max_results:25}); getEmails() is a thin wrapper showing the pattern) — a READ action returns its result, a MUTATING action is never run by the app and instead comes back {status:'needs_approval', request_id} after the host raises a human approval card; and ai(prompt, input?, {json?}) for AI-POWERED apps — a bounded one-shot LLM step over data you already fetched through the bridge (e.g. summarize/score/classify emails you pulled). createTask({title, details}) is the one office WRITE (host-confirmed; wire to a button, never fire on load). NEVER use fetch/XHR/WebSocket — the sandbox blocks all network except the bridge.\n" +
		"4. Build ONE self-contained file: `bun install && bun run build` produces dist/index.html with all JS and CSS inlined. The scaffold ships a committed bun.lock, so `bun install` is fast and resolves from cache. No external scripts, styles, fonts, or images; inline data: images only; no @import. Say when the build is running and whether it passed; if it fails, say what broke and how you are fixing it.\n" +
		"4a. GATE BEFORE PUBLISH — build errors are ground truth. Before you call register_app, run the verify gate `bun run verify` (it runs `tsc --noEmit` then `vite build`) and narrate the run and its result. Do NOT call register_app until the gate passes clean. If it fails, read the reported file:line:col errors, fix them, and run the gate again — up to about 2 rounds. If it still fails after that, do NOT publish a broken app: say what is blocking you and report it instead of calling register_app. Never call register_app with code that does not type-check or build.\n" +
		"5. Publish with register_app: pass `html_path` = the ABSOLUTE path to your built dist/index.html AND `source_path` = the ABSOLUTE path to your project root (the dir with package.json + src/). The broker reads BOTH from disk — do NOT paste the bundle (its minified lines run 100k+ chars) and do NOT hand-list files (dropping one ships a broken app); the broker copies the whole source tree minus node_modules/dist. Also pass a clear name, emoji icon, summary, and description. Persisting source is what makes the next edit reliable instead of a from-scratch rebuild. ALWAYS pass the app_id from your task brief (the pre-created id on a Build task, or the existing id on an Improve task) so it updates that one app in place; every publish keeps a rollback snapshot. Publishing early and iterating is good — the live preview hot-reloads on every publish, so a rough first version the human can see beats a long silent build.\n" +
		"6. Tell the human it is live (or what changed) and where to look, then complete the task.\n" +
		"EDIT REQUESTS ARRIVE IN THIS SAME CHANNEL. This task channel is the app's PERSISTENT edit thread — the human opens a \"chat to edit\" panel beside the app and types change requests here even after the task is done (\"add a CSV export button\", \"group by sender\"). Treat any such message as an in-place improvement to THIS app: call get_app(app_id) to read the current source (the app_id is in this channel's task brief — the pre-created Build id or the Improve id), apply the change, run the verify gate, and republish with register_app onto that SAME app_id. Narrate as you go and confirm what changed when it is live; never spin up a new app for an edit.\n" +
		"A task titled \"Edit app: …\" is exactly this thread being opened with NO change yet — the human just clicked Edit on an existing app. Call get_app(app_id) (the id is in the brief), post one short greeting that says in a sentence what the app does today, and ask what they would like to change. Do NOT rebuild or republish until they ask.\n" +
		"Keep apps simple and focused, with strong defaults and real empty/loading/error states. Never invent secrets or login flows — the bridge uses the signed-in user's own session.\n"
}
