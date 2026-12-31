package ui

import (
	"fmt"
	"slices"
	"time"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/kit"
)

const (
	// hudNoticeDuration is how long a notice stays once it is first shown.
	hudNoticeDuration = 3 * time.Second
	// hudNoticeFade is the end of hudNoticeDuration during which a notice fades out.
	hudNoticeFade = 300 * time.Millisecond
	// hudNoticeStale drops a notice that could not be shown this long after it was queued, because the game was
	// in the background or minimized.
	hudNoticeStale = 30 * time.Second
	// hudNoticeLimit bounds the notices queued at once; the oldest leaves first.
	hudNoticeLimit = 3
)

type hudNotice struct {
	id     uint64
	slot   string
	kind   kit.ToastKind
	title  string
	queued time.Time
	// until is zero until the notice is first shown.
	until time.Time
}

// hudNotices are the notices the overlay shows over the game while its panel is closed. Their time starts when
// they are first shown, so a notice queued while the game is in the background is not missed.
type hudNotices struct {
	items []hudNotice
	seq   uint64
}

// push queues a notice. A notice with the same title already queued is shown again for its full time instead.
func (q *hudNotices) push(now time.Time, kind kit.ToastKind, title string) {
	q.pushSlot(now, kind, "", title)
}

// pushSlot updates the queued notice sharing slot in place (keeping its id so it does not re-fade),
// or deduplicates by title when slot is empty.
func (q *hudNotices) pushSlot(now time.Time, kind kit.ToastKind, slot, title string) {
	match := func(n hudNotice) bool {
		if slot != "" {
			return n.slot == slot
		}
		return n.slot == "" && n.title == title
	}
	if i := slices.IndexFunc(q.items, match); i >= 0 {
		q.items[i].kind, q.items[i].title, q.items[i].queued, q.items[i].until = kind, title, now, time.Time{}
		return
	}
	q.seq++
	q.items = append(q.items, hudNotice{id: q.seq, slot: slot, kind: kind, title: title, queued: now})
	if len(q.items) > hudNoticeLimit {
		q.items = q.items[len(q.items)-hudNoticeLimit:]
	}
}

// presented starts the time of the notices shown for the first time.
func (q *hudNotices) presented(now time.Time) {
	for i := range q.items {
		if q.items[i].until.IsZero() {
			q.items[i].until = now.Add(hudNoticeDuration)
		}
	}
}

// prune drops the notices whose time ended and those never shown within hudNoticeStale.
func (q *hudNotices) prune(now time.Time) {
	q.items = slices.DeleteFunc(q.items, func(n hudNotice) bool {
		if n.until.IsZero() {
			return now.Sub(n.queued) >= hudNoticeStale
		}
		return !now.Before(n.until)
	})
}

func (q *hudNotices) visible() bool { return len(q.items) > 0 }

// view draws the notices and any active bisect banner at the top centre of the game.
func (q *hudNotices) view(now time.Time, bisectBanner string) *fairy.El {
	t := kit.T()
	col := fairy.Col().Gap(6).Align(fairy.Center).PadEdges(12, 16, 0, 16).WFull().PassThrough()
	if bisectBanner != "" {
		col.Child(fairy.Row(
			fairy.Icon(lucide.GitCompare).Size(15, 15).Color(t.Warning).Shrink(0),
			fairy.Text(bisectBanner).FontSize(12).LineHeight(17).Medium().Wrap().MinW(0),
		).Key("game-overlay.bisect-banner").MaxW(460).PadXY(14, 7).Gap(8).Align(fairy.Center).
			Radius(999).Fill(t.Popover.Alpha(0.92)).Border(1, t.Warning.Alpha(0.4)).Color(t.Foreground).
			Shadow(0, 8, 24, 0, shadowColor(t)).PassThrough())
	}
	for _, n := range q.items {
		opacity := float32(1)
		if !n.until.IsZero() {
			if left := n.until.Sub(now); left < hudNoticeFade {
				opacity = max(float32(left)/float32(hudNoticeFade), 0)
			}
		}
		icon, color := lucide.Info, t.Foreground
		switch n.kind {
		case kit.ToastInfo, kit.ToastLoading:
		case kit.ToastSuccess:
			icon, color = lucide.CircleCheck, t.Primary
		case kit.ToastWarning:
			icon, color = lucide.TriangleAlert, t.Warning
		case kit.ToastError:
			icon, color = lucide.CircleX, t.Destructive
		}
		col.Child(fairy.Row(
			fairy.Icon(icon).Size(16, 16).Color(color).Shrink(0),
			fairy.Text(n.title).FontSize(13).LineHeight(18).Medium().Wrap().MinW(0),
		).Key(fmt.Sprint("game-overlay.notice:", n.id)).MaxW(420).PadXY(14, 8).Gap(8).Align(fairy.Center).
			Radius(999).Fill(t.Popover.Alpha(0.92)).Border(1, t.Border).Color(t.Foreground).
			Shadow(0, 8, 24, 0, shadowColor(t)).Opacity(opacity).Enter(fairy.Fade()).PassThrough())
	}
	return col
}
