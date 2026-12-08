package ui

import (
	"testing"
	"time"

	"github.com/myparsleycat/fairy/kit"
)

// The overlay window stays shown while a notice is visible, so a notice that never expires would keep the game
// from presenting to the display directly, and one that expires before it is shown would be lost.
func TestHUDNoticesExpireOnlyAfterTheyAreShown(t *testing.T) {
	start := time.Unix(1000, 0)
	var q hudNotices
	q.push(start, kit.ToastSuccess, "reloaded")

	// The game is in the background: the notice waits.
	q.prune(start.Add(hudNoticeDuration * 2))
	if !q.visible() {
		t.Fatal("notice dropped before it was shown")
	}

	shown := start.Add(hudNoticeDuration * 2)
	q.presented(shown)
	q.presented(shown.Add(time.Second))
	q.prune(shown.Add(hudNoticeDuration - time.Millisecond))
	if !q.visible() {
		t.Fatal("notice dropped before its time ended")
	}
	q.prune(shown.Add(hudNoticeDuration))
	if q.visible() {
		t.Fatal("notice kept after its time ended")
	}

	q.push(start, kit.ToastInfo, "never shown")
	q.prune(start.Add(hudNoticeStale))
	if q.visible() {
		t.Fatal("notice never shown kept past hudNoticeStale")
	}
}

func TestHUDNoticesMergeAndBound(t *testing.T) {
	now := time.Unix(1000, 0)
	var q hudNotices
	q.push(now, kit.ToastInfo, "a")
	q.presented(now)
	q.push(now.Add(2*time.Second), kit.ToastInfo, "a")
	if len(q.items) != 1 || !q.items[0].until.IsZero() {
		t.Fatalf("repeated notice not merged and restarted: %+v", q.items)
	}

	for _, title := range []string{"b", "c", "d"} {
		q.push(now, kit.ToastInfo, title)
	}
	if len(q.items) != hudNoticeLimit || q.items[0].title != "b" {
		t.Fatalf("queue not bounded to the newest notices: %+v", q.items)
	}
}
