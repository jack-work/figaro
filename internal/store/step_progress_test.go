package store

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/progress"
)

func threeConversations(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "arias")
	b, err := NewXwalBackend(root, 0)
	if err != nil {
		t.Fatal(err)
	}
	outfit, err := b.CreateOutfit("o", kv("system.model", "m"))
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		conv, err := b.CreateConversation(outfit)
		if err != nil {
			t.Fatal(err)
		}
		ir, err := b.OpenFigIR(conv)
		if err != nil {
			t.Fatal(err)
		}
		for i := range 3 {
			if _, err := ir.Append(arialog.Entry[message.Message]{Payload: message.Message{
				Role:    message.RoleInput,
				Content: []message.Content{message.TextContent(strings.Repeat("x", 64+i))},
			}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	return root
}

// systemd extends a migrating start only while the progress counter moves,
// and a channel rewrite on a large store runs for minutes: it must move the
// counter as it goes, not once around the whole step.
func TestASlowChannelStepMovesTheStartsProgressSegmentBySegment(t *testing.T) {
	root := threeConversations(t)
	seen := map[string]int64{}
	var order []string
	slow := func(root string) error {
		return rewriteChannel(root, chanIR, func() any { return nil },
			func(n *migrateNode, _ []byte) ([]byte, error) {
				time.Sleep(2 * time.Millisecond)
				if _, ok := seen[n.name]; !ok {
					_, seen[n.name] = progress.Sample()
					order = append(order, n.name)
				}
				return nil, nil
			})
	}
	saved := channelMigrations
	channelMigrations = map[string][]channelMigration{chanIR: {{to: 99, run: slow}}}
	defer func() { channelMigrations = saved }()
	if err := migrateChannels(root, map[string]int{chanIR: 5}); err != nil {
		t.Fatal(err)
	}
	if len(order) < 3 {
		t.Fatalf("the step saw nodes %v, want three conversations", order)
	}
	counts := make([]int64, len(order))
	for i, name := range order {
		counts[i] = seen[name]
	}
	for i := 1; i < len(counts); i++ {
		if counts[i] <= counts[i-1] {
			t.Fatalf("the counter stood still between nodes while the step ran: %v", counts)
		}
	}
}

func TestAPerFormStepMovesTheStartsProgressFormByForm(t *testing.T) {
	ids := []string{"a", "b", "c", "d", "e"}
	_, before := progress.Sample()
	if _, err := eachForm(ids, func(string) (bool, error) { return false, nil }); err != nil {
		t.Fatal(err)
	}
	if _, after := progress.Sample(); after-before < int64(len(ids)) {
		t.Fatalf("progress moved by %d over %d forms", after-before, len(ids))
	}
}
