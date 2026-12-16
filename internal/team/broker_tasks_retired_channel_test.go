package team

import (
	"strings"
	"testing"

	"github.com/nex-crm/wuphf/internal/channel"
)

// A from-scratch kickoff still names channel "general". With that room
// switched off, persisting the slug wedges the task: every later mutation
// 404s on "channel not found" before it can rewrite the channel.
func TestFromScratchKickoffDoesNotPersistRetiredGeneral(t *testing.T) {
	restore := channel.SetGeneralEnabledForTest(false)
	defer restore()

	tasks := blankSlateOfficeTasksFromBlueprint(scratchFoundingTeamBlueprint("Acme", "", "ship it"))
	if len(tasks) != 1 {
		t.Fatalf("kickoff tasks = %d, want 1", len(tasks))
	}
	if tasks[0].ID != "from-scratch-1" {
		t.Fatalf("id = %q, want from-scratch-1", tasks[0].ID)
	}
	want := DMSlugFor("cos")
	if tasks[0].Channel != want {
		t.Fatalf("channel = %q, want owner DM %q", tasks[0].Channel, want)
	}
	if strings.EqualFold(tasks[0].Channel, GeneralChannelSlug) {
		t.Fatalf("kickoff persisted retired channel %q", tasks[0].Channel)
	}
}

// Tasks already saved with channel "general" have to be editable. The 404
// used to fire before the mutation, so the UI could not repair them.
func TestEditRecoversTaskStoredOnRetiredGeneral(t *testing.T) {
	restore := channel.SetGeneralEnabledForTest(false)
	defer restore()

	b := newRawTestBroker(t)
	b.mu.Lock()
	b.members = []officeMember{{Slug: "cos", Name: "Chief of Staff", BuiltIn: true}}
	b.tasks = []teamTask{{
		ID: "from-scratch-1", Channel: GeneralChannelSlug, Title: "Kick off",
		Owner: "cos", status: "in_progress", CreatedBy: "wuphf",
	}}
	b.mu.Unlock()

	got, err := b.MutateTask(TaskPostRequest{
		Action: "edit", ID: "from-scratch-1",
		Title: "Kick off the directive", CreatedBy: "human",
	})
	if err != nil {
		t.Fatalf("edit: %v", err)
	}
	want := DMSlugFor("cos")
	if got.Task.Channel != want {
		t.Fatalf("channel = %q, want %q", got.Task.Channel, want)
	}
	if got.Task.Title != "Kick off the directive" {
		t.Fatalf("title = %q", got.Task.Title)
	}
}
