package team

import (
	"strings"
	"testing"
)

// containsFold reports whether s contains substr, case-insensitively.
func containsFold(s, substr string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(substr))
}

func TestAppBuilderPromptBlock_HasVerifyGateGuidance(t *testing.T) {
	block := appBuilderPromptBlock()

	// 1. It names the verify gate and the underlying type-check command.
	for _, phrase := range []string{"bun run verify", "verify", "tsc --noEmit"} {
		if !containsFold(block, phrase) {
			t.Errorf("appBuilderPromptBlock missing gate phrase %q", phrase)
		}
	}

	// 2. It ties the gate to register_app — must pass before publishing.
	if !containsFold(block, "register_app") {
		t.Fatalf("appBuilderPromptBlock no longer mentions register_app")
	}
	gatesPublish := containsFold(block, "before you call register_app") ||
		containsFold(block, "until the gate passes") ||
		containsFold(block, "do not call register_app")
	if !gatesPublish {
		t.Errorf("appBuilderPromptBlock missing 'gate before register_app' guidance")
	}

	// 3. It mandates a bounded retry / auto-fix loop.
	boundedRetry := containsFold(block, "up to about 2 rounds") ||
		(containsFold(block, "round") && containsFold(block, "again"))
	if !boundedRetry {
		t.Errorf("appBuilderPromptBlock missing bounded-retry guidance")
	}

	// 4. It refuses to publish a broken app on persistent failure.
	noPublishOnFail := containsFold(block, "blocking") &&
		(containsFold(block, "do not publish") ||
			containsFold(block, "instead of calling register_app") ||
			containsFold(block, "does not type-check or build"))
	if !noPublishOnFail {
		t.Errorf("appBuilderPromptBlock missing 'do not publish a broken app' guidance")
	}
}

func TestAppsAwarenessPromptBlock_OmitsVerifyGate(t *testing.T) {
	block := appsAwarenessPromptBlock()

	for _, phrase := range []string{"bun run verify", "tsc --noEmit"} {
		if containsFold(block, phrase) {
			t.Errorf("appsAwarenessPromptBlock should not contain builder-only phrase %q", phrase)
		}
	}
}

func TestAppsAwarenessExplicitRequest(t *testing.T) {
	block := appsAwarenessPromptBlock()
	if !strings.Contains(block, "build it yourself and publish it with register_app") {
		t.Error("missing explicit build and publish instruction")
	}
	for _, clause := range []string{"just confirm it is underway", "the App Builder builds it", "you do not."} {
		if containsFold(block, clause) {
			t.Errorf("obsolete awareness clause %q", clause)
		}
	}
}

func TestAppsPromptBlockByRole(t *testing.T) {
	for _, tc := range []struct {
		slug, role string
		builder    bool
	}{
		{"designer", "Designer", false}, {appBuilderSlug, "Engineer", true}, {"engineer", "App Builder", true},
	} {
		t.Run(tc.slug, func(t *testing.T) {
			block := appsPromptBlock(tc.slug, tc.role)
			if strings.Contains(block, "YOU ARE THE APP BUILDER") != tc.builder {
				t.Error("incorrect builder identity")
			}
			if strings.Contains(block, "APP-BUILDING PLAYBOOK") == tc.builder {
				t.Error("incorrect neutral heading")
			}
			for _, phrase := range []string{"Build Pomodoro timer app", "When the brief supplies a scaffolded app ID, publish onto that exact ID"} {
				if !strings.Contains(block, phrase) {
					t.Errorf("missing %q", phrase)
				}
			}
		})
	}
}
