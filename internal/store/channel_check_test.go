package store

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/message"
)

func twoArias(t *testing.T) (*XwalBackend, string, string) {
	t.Helper()
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = be.Close() })
	label, err := be.CreateOutfit("d", message.Patch{})
	if err != nil {
		t.Fatal(err)
	}
	a, err := be.CreateConversation(label)
	if err != nil {
		t.Fatal(err)
	}
	b, err := be.CreateConversation(label)
	if err != nil {
		t.Fatal(err)
	}
	return be, a, b
}

// A cold IR check reads and hashes every segment. It used to run under the
// store-wide lock, so every LastTS, Meta and handle of every other aria
// waited for it.
func TestASlowChannelCheckDoesNotBlockLastTSOrMetaOnAnotherAria(t *testing.T) {
	be, slow, other := twoArias(t)
	if _, err := be.handle(other); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	entered := make(chan struct{})
	check := be.checkChannel
	be.checkChannel = func(node, channel string) error {
		if node == slow {
			close(entered)
			<-release
		}
		return check(node, channel)
	}
	opened := make(chan error, 1)
	go func() {
		_, err := be.handle(slow)
		opened <- err
	}()
	<-entered

	done := make(chan struct{})
	go func() {
		be.LastTS(other)
		_, _ = be.Meta(other)
		_, _ = be.handle(other)
		be.touch(other)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("LastTS, Meta and handle on another aria waited for a channel check")
	}
	close(release)
	if err := <-opened; err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentOpensOfOneAriaCheckItsChannelOnce(t *testing.T) {
	be, id, _ := twoArias(t)
	var runs atomic.Int32
	release := make(chan struct{})
	check := be.checkChannel
	be.checkChannel = func(node, channel string) error {
		if node == id && channel == chanIR {
			runs.Add(1)
			<-release
		}
		return check(node, channel)
	}
	var wg sync.WaitGroup
	handles := make([]*ariaHandle, 8)
	for i := range handles {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			h, err := be.handle(id)
			if err != nil {
				t.Error(err)
			}
			handles[i] = h
		}(i)
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if n := runs.Load(); n != 1 {
		t.Fatalf("channel checked %d times for 8 concurrent opens, want 1", n)
	}
	for _, h := range handles[1:] {
		if h != handles[0] {
			t.Fatal("concurrent opens built different handles")
		}
	}
}

func TestAnEvictedAriaIsNotCheckedAgain(t *testing.T) {
	be, id, _ := twoArias(t)
	var runs atomic.Int32
	check := be.checkChannel
	be.checkChannel = func(node, channel string) error {
		if node == id && channel == chanIR {
			runs.Add(1)
		}
		return check(node, channel)
	}
	if _, err := be.handle(id); err != nil {
		t.Fatal(err)
	}
	be.dropHandle(id)
	if _, err := be.handle(id); err != nil {
		t.Fatal(err)
	}
	if n := runs.Load(); n != 1 {
		t.Fatalf("channel checked %d times across an eviction, want 1", n)
	}
}

func TestADeletedAriaIsCheckedAgain(t *testing.T) {
	be, id, _ := twoArias(t)
	if _, err := be.handle(id); err != nil {
		t.Fatal(err)
	}
	if err := be.Remove(id, false); err != nil {
		t.Fatal(err)
	}
	if _, err := be.handle(id); err == nil {
		t.Fatal("a deleted aria opened from a remembered check")
	}
}
