package attention

// Feed notices (§7.4 "Feed notices", W30, Decision 140). A done feed edition (a brief item of a feed schedule) may carry
// one notice in its result; it becomes one reminder on the matrix row feed_notice, attached to the edition, so at most
// one per batch. Its id is the digest of the normalized link, and the queue is idempotent by id, so a link is notified
// once ever. The notice goes through offer like every other reminder (quiet hours, merge window, daily limit, mute).
// The interest it is about is the interest of the notice's section on the edition: an interest that is not open gets
// no notice, a blocked topic holds back only the notice, and when an interest ends its notices not yet sent are
// withdrawn. The task module checked the result before the edition moved to done (§7.3), so here it is only read.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/instances"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// FeedPrefix starts the delivery id of a feed notice.
const FeedPrefix = "feed:"

// feedPrefixEnd is the first id after every FeedPrefix id (';' follows ':'), so the ids are one range of the primary key.
const feedPrefixEnd = "feed;"

// FeedNoticeID is the delivery id of the notice about link: one per normalized link, ever.
func FeedNoticeID(link string) string {
	sum := sha256.Sum256([]byte(domain.NormalizeLink(link)))
	return FeedPrefix + hex.EncodeToString(sum[:16])
}

// feedResult is what a notice is made of in an edition's result (result fields of the template write-feed, C.7).
type feedResult struct {
	Sections []struct {
		Interest string `json:"interest"`
		Title    string `json:"title"`
	} `json:"sections"`
	Notice *struct {
		Section  string `json:"section"`
		Text     string `json:"text"`
		Priority string `json:"priority"`
		Source   string `json:"source"`
	} `json:"notice"`
}

// noticeOf returns an edition's notice and the interest it is about (the interest of its section); ok is false when the
// edition carries no notice.
func noticeOf(ed domain.Item) (r feedResult, interest string, ok bool) {
	if json.Unmarshal(ed.Spec, &r) != nil || r.Notice == nil {
		return r, "", false
	}
	for _, s := range r.Sections {
		if s.Title == r.Notice.Section {
			return r, s.Interest, true
		}
	}
	return r, "", false
}

// feedNotice offers the notice of a done edition of a feed schedule, if it has one.
func (a *Attention) feedNotice(tx *store.Tx, pol policy.Policy, ed domain.Item) error {
	r, interest, ok := noticeOf(ed)
	if !ok {
		return nil
	}
	if _, pack, found, err := instances.TaskOf(tx, ed); err != nil || !found || pack != feedPack {
		return err
	}
	in, err := items.Get(tx, interest)
	if isNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	n := r.Notice
	if in.Kind != domain.KindInterest || in.Phase != domain.PhaseOpen || pol.InterestSettings().Blocks(in.Title, n.Section) {
		return nil // an ended interest has no notices; a blocked topic holds back only the notice, the article stays published
	}
	ver, err := command.Version(tx, ed.ID)
	if err != nil {
		return err
	}
	prio := domain.PriorityLow // ordinary: merged within the window; time_sensitive: on its own; never high or urgent
	if n.Priority == "time_sensitive" {
		prio = domain.PriorityNormal
	}
	summary := strings.TrimSpace(n.Text)
	if summary != "" {
		summary += "\n"
	}
	return a.offer(tx, pol, held{id: FeedNoticeID(n.Source), item: ed.ID, class: domain.DeliveryReminder, priority: prio, version: ver,
		content: domain.DeliveryContent{Title: n.Section, Summary: summary + domain.MDLink(domain.T("原文", "Source"), n.Source), WebURL: a.o.WebURL(ed.ID)}})
}

// withdrawFeed withdraws the notices about interest that have not been sent: held (quiet hours, merge window), not yet
// claimed, or Web unread not yet read. Withdrawn ones are remembered as done, so a later event of the edition does not
// offer them again. Notices already sent, or merged into a digest, stay.
func (a *Attention) withdrawFeed(tx *store.Tx, interest string) error {
	type notice struct{ id, edition string }
	var held, sent []notice
	each := func(out *[]notice) func(*store.Rows) error {
		return func(r *store.Rows) error {
			var n notice
			if err := r.Scan(&n.id, &n.edition); err != nil {
				return err
			}
			*out = append(*out, n)
			return nil
		}
	}
	if err := scan(tx, each(&held), `SELECT id, item FROM attention_held WHERE id >= ? AND id < ?`, FeedPrefix, feedPrefixEnd); err != nil {
		return err
	}
	if err := scan(tx, each(&sent), `SELECT id, item FROM delivery_delivery WHERE id >= ? AND id < ?
		AND (state = 'pending' OR state = 'fallback_web' AND read_at = 0)`, FeedPrefix, feedPrefixEnd); err != nil {
		return err
	}
	about := map[string]bool{} // edition → its notice is about interest
	of := func(edition string) (bool, error) {
		if v, ok := about[edition]; ok {
			return v, nil
		}
		ed, err := items.Get(tx, edition)
		if isNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		_, in, _ := noticeOf(ed)
		about[edition] = in == interest
		return about[edition], nil
	}
	for _, n := range append(held, sent...) {
		hit, err := of(n.edition)
		if err != nil {
			return err
		}
		if !hit {
			continue
		}
		if _, err := tx.Exec(`DELETE FROM attention_held WHERE id = ?`, n.id); err != nil {
			return err
		}
		if _, err := a.o.Queue.Withdraw(tx, n.id); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO attention_done (id) VALUES (?)`, strings.TrimSuffix(n.id, AgentSuffix)); err != nil {
			return err
		}
	}
	return nil
}
