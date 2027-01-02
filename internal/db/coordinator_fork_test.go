package db

import (
	"errors"
	"reflect"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestCoordinatorForkTranscript(t *testing.T) {
	d, binding, _ := channelFixture(t)
	id := binding.ThreadID
	_, err := d.UpdateThread(id, model.ThreadPatch{Driver: pointer("codex"), Model: pointer("sample"), Effort: pointer("high"),
		Charter: pointer("Prepare the release"), RemoteSessionID: pointer("original"), ContextTokens: pointer(90), ContextWindow: pointer(900)})
	check(t, err)
	worker, err := d.CreateThread(model.Thread{ProjectID: binding.ProjectID, ParentThreadID: &id, Status: "running"})
	check(t, err)
	_, err = d.EnqueueQueuedTurn(model.QueuedTurn{ProjectID: binding.ProjectID, ThreadID: id, Content: "later"})
	check(t, err)
	add := func(m model.Message) *model.Message {
		m.ThreadID = id
		row, err := d.CreateMessage(m, nil)
		check(t, err)
		return row
	}
	first := add(model.Message{Role: "user", Content: "question", AuthorLabel: "Guest", ChannelOrigin: &model.ChannelOrigin{}, HiddenContext: "private"})
	hidden := add(model.Message{Role: "user", Content: "Approval approved.", HiddenContext: "Approval recorded"})
	for _, decision := range []string{"approved", "denied"} {
		legacy := "The authenticated owner " + decision + " the federated draft. Do not resend it."
		for _, context := range []string{legacy, "Approval req was " + decision + ". " + legacy} {
			add(model.Message{Role: "user", Content: "Approval " + decision + ".", HiddenContext: context})
		}
	}
	add(model.Message{Role: "assistant", Status: "interrupted", Content: "*[Turn stopped by user]*"})
	answer := add(model.Message{Role: "assistant", Content: "answer", AuthorLabel: "Test",
		Usage: map[string]any{"input_tokens": 50}, WorkedMS: 123, PeerOrigin: &first.ID, Peer: &model.PeerRef{Kind: "reply", State: "delivered", MessageID: "receipt"},
		ReplyTo: &model.ReplyRef{MessageID: first.ID, BlockIndex: pointer(2), Excerpt: "snippet"}})
	followUp := add(model.Message{Role: "user", Content: "follow up", ReplyTo: &model.ReplyRef{MessageID: hidden.ID}})
	stream := add(model.Message{Role: "assistant", Status: "streaming", Content: "partial"})
	// Tied timestamps must preserve row order even though IDs are random.
	_, err = d.conn.Exec("UPDATE messages SET created_at=? WHERE thread_id=?", first.CreatedAt, id)
	answer.CreatedAt, followUp.CreatedAt = first.CreatedAt, first.CreatedAt
	check(t, err)
	parent, err := d.GetThread(id)
	check(t, err)
	original, err := d.ListMessages(id, 20)
	check(t, err)
	bindings, err := d.ListChannelBindings(binding.ProjectID, "")
	check(t, err)
	for _, cutoff := range []string{hidden.ID, stream.ID, "missing"} {
		_, _, err := d.ForkCoordinator(*parent, "", cutoff, nil)
		if !errors.Is(err, ErrMessageNotFound) {
			t.Fatalf("invalid cutoff: %v", err)
		}
	}
	full, n, err := d.ForkCoordinator(*parent, "", "", nil)
	check(t, err)
	equal(t, n, 3)
	mid, n, err := d.ForkCoordinator(*parent, "", answer.ID, nil)
	check(t, err)
	equal(t, n, 2)
	if full.Handle == mid.Handle || full.Title == mid.Title || full.Title != parent.Title+" (fork)" {
		t.Fatal("duplicate fork identity")
	}
	for i, peer := range []*model.Thread{full, mid} {
		got, err := d.GetThread(peer.ID)
		check(t, err)
		if got.IsDefault || got.Role != "coordinator" || got.Handle == "" || got.Handle == parent.Handle || got.ParentThreadID != nil || got.Status != "idle" ||
			got.ChannelMain || got.ChannelMode != "" || got.PendingRequest != nil || got.RemoteSessionID != "" || got.ContextTokens != 0 ||
			got.Driver != parent.Driver || got.Model != parent.Model || got.Effort != parent.Effort || got.Charter != parent.Charter ||
			got.Workdir != parent.Workdir || got.ProjectID != parent.ProjectID {
			t.Fatalf("bad fork: %+v", got)
		}
		rows, err := d.ListMessages(peer.ID, 20)
		check(t, err)
		equal(t, len(rows), 3-i)
		for j, src := range []*model.Message{first, answer, followUp}[:len(rows)] {
			m := rows[j]
			if m.ThreadID != peer.ID || m.ID == src.ID || m.CreatedAt != src.CreatedAt || m.Role != src.Role || m.Content != src.Content ||
				m.AuthorLabel != src.AuthorLabel || m.WorkedMS != src.WorkedMS || m.HiddenContext != "" || m.Peer != nil || m.PeerOrigin != nil ||
				m.ChannelOrigin != nil || len(m.Usage) != 0 {
				t.Fatalf("bad copy: %+v", m)
			}
		}
		ref := rows[1].ReplyTo
		if ref == nil || ref.MessageID != rows[0].ID || ref.Excerpt != "snippet" || ref.BlockIndex == nil || *ref.BlockIndex != 2 || i == 0 && rows[2].ReplyTo != nil {
			t.Fatal("incorrect reply mapping")
		}
		queue, err := d.ListQueuedTurns(peer.ID)
		check(t, err)
		equal(t, len(queue), 0)
	}
	after, err := d.GetThread(id)
	check(t, err)
	messages, err := d.ListMessages(id, 20)
	check(t, err)
	current, err := d.ListChannelBindings(binding.ProjectID, "")
	check(t, err)
	if !reflect.DeepEqual(parent, after) || !reflect.DeepEqual(original, messages) || !reflect.DeepEqual(bindings, current) {
		t.Fatal("source or binding changed")
	}
	child, err := d.GetThread(worker.ID)
	check(t, err)
	equal(t, *child.ParentThreadID, id)
	equal(t, child.Status, "running")
	queue, err := d.ListQueuedTurns(id)
	check(t, err)
	equal(t, len(queue), 1)
}

func TestCoordinatorForkNoAuthority(t *testing.T) {
	d, _, source, _ := approvalFixture(t)
	t.Setenv("TERRACE_SVP_THREAD", source.ID)
	approval := recordApproval(t, d, source, model.ApprovalIntent{Category: "git_push", Action: "Publish", Target: "sample", Risk: "high", Scope: "once"})
	before, err := d.GetThread(source.ID)
	check(t, err)
	if !before.IsSVP() || before.PendingRequest == nil {
		t.Fatal("fixture missing authority")
	}
	peer, _, err := d.ForkCoordinator(*before, "Branch", "", nil)
	check(t, err)
	after, err := d.GetThread(source.ID)
	check(t, err)
	fresh, err := d.GetThread(peer.ID)
	check(t, err)
	if !reflect.DeepEqual(before, after) || fresh.IsSVP() || fresh.PendingRequest != nil {
		t.Fatal("copied authority or changed source")
	}
	approvals, err := d.ListThreadApprovals(peer.ID)
	check(t, err)
	equal(t, len(approvals), 0)
	approvals, err = d.ListThreadApprovals(source.ID)
	check(t, err)
	equal(t, len(approvals), 1)
	equal(t, approvals[0].ID, approval.ID)
}
