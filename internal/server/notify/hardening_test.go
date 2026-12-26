package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/server/gateway/seal"
)

var bg = context.Background()

func localStore(t *testing.T) *Store {
	t.Helper()
	store := NewStore(databasetest.One(t, Models()), testSealer(t))
	store.allowPrivate = true
	return store
}

func addTarget(t *testing.T, s *Store, name, url, repo string, events ...string) Target {
	t.Helper()
	got, err := s.CreateTarget(bg, TargetInput{Name: name, URL: url, Events: events, RepoFilter: &repo}, "root")
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func eventually(t *testing.T, what string, is func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if is() {
			return
		}
	}
	t.Fatalf("%s did not happen in 10s", what)
}

func hookServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // so the server notices the client leave
		h(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func TestASlowTargetDoesNotStarveLaterTargets(t *testing.T) {
	store := localStore(t)
	var fast atomic.Int32
	ts := hookServer(t, func(_ http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fast" {
			fast.Add(1)
			return
		}
		<-r.Context().Done()
	})
	// More slow targets than are sent to at once, all ahead of the one that answers.
	const slow = 2*targetsAtOnce + 1
	for i := range slow {
		addTarget(t, store, fmt.Sprintf("slow-%d", i), ts.URL+"/slow", "", EventReviewHighRisk)
	}
	addTarget(t, store, "fast", ts.URL+"/fast", "", EventReviewHighRisk)
	d := newDispatcher(store, nil, 200*time.Millisecond, time.Millisecond)
	defer d.Close()
	d.Emit(Event{Type: EventReviewHighRisk, Repo: "acme/api", Title: "t"})
	eventually(t, "the delivery to the target that answers", func() bool { return fast.Load() == 1 })
	// The ones that ran out of time are on record as having failed.
	eventually(t, "a record of every delivery", func() bool {
		all, err := store.ListDeliveries(bg, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		failed := 0
		for _, one := range all {
			if !one.OK && one.Error != "" {
				failed++
			}
		}
		return len(all) == slow+1 && failed == slow
	})
}

func TestAFloodFromOneRepoDoesNotDropAnotherReposCriticalAlert(t *testing.T) {
	store := localStore(t)
	hold := make(chan struct{})
	var calm atomic.Int32
	ts := hookServer(t, func(_ http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/calm" {
			calm.Add(1)
			return
		}
		select {
		case <-hold:
		case <-r.Context().Done():
		}
	})
	addTarget(t, store, "noisy", ts.URL+"/noisy", "acme/noisy", EventReviewHighRisk, EventReviewIncomplete, EventReviewCriticalVuln)
	addTarget(t, store, "calm", ts.URL+"/calm", "acme/calm", EventReviewCriticalVuln)
	d := newDispatcher(store, nil, 20*time.Second, time.Millisecond)
	defer d.Close()
	defer close(hold)
	for range 10 * maxWaiting {
		for _, typ := range []string{EventReviewHighRisk, EventReviewIncomplete, EventReviewCriticalVuln} {
			d.Emit(Event{Type: typ, Repo: "acme/noisy", Title: "again"})
		}
	}
	d.Emit(Event{Type: EventReviewCriticalVuln, Repo: "acme/calm", Title: "the one that matters"})
	eventually(t, "the other repository's alert", func() bool { return calm.Load() == 1 })
}

func TestEventsThatComeFasterThanTheyAreSentAreDeliveredAsOneThatSaysSo(t *testing.T) {
	store := localStore(t)
	hold := make(chan struct{})
	got := make(chan Event, 16)
	ts := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var ev Event
		_ = json.NewDecoder(r.Body).Decode(&ev)
		got <- ev
		<-hold
	}))
	t.Cleanup(ts.Close)
	addTarget(t, store, "hook", ts.URL+"/hook", "", EventReviewHighRisk)
	d := newDispatcher(store, nil, 20*time.Second, time.Millisecond)
	defer d.Close()
	send := func(title string) {
		d.Emit(Event{Type: EventReviewHighRisk, Repo: "acme/api", Title: title, Summary: "s"})
	}
	send("first")
	if ev := <-got; ev.Title != "first" || ev.Merged != 0 {
		t.Fatalf("first delivery = %+v", ev)
	}
	for i := range 4 {
		send(fmt.Sprintf("later %d", i))
	}
	close(hold)
	if ev := <-got; ev.Title != "later 3" || ev.Merged != 3 || !strings.Contains(ev.Summary, "3 earlier") {
		t.Errorf("second delivery = %+v, want the newest, standing for the 3 before it", ev)
	}
	eventually(t, "the lane being forgotten", func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return len(d.lanes) == 0 && d.waiting == 0
	})
	if len(got) != 0 {
		t.Errorf("%d more deliveries than events left to tell of", len(got))
	}
}

func TestMoreRepositoriesThanMayWaitAreDroppedAndNeverBlockTheCaller(t *testing.T) {
	store := localStore(t)
	hold := make(chan struct{})
	ts := hookServer(t, func(http.ResponseWriter, *http.Request) { <-hold })
	addTarget(t, store, "hook", ts.URL+"/hook", "", EventReviewHighRisk)
	d := newDispatcher(store, nil, 20*time.Second, time.Millisecond)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 4 * maxWaiting {
			d.Emit(Event{Type: EventReviewHighRisk, Repo: fmt.Sprintf("acme/r%d", i), Title: "t"})
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Emit blocked its caller")
	}
	d.mu.Lock()
	waiting := d.waiting
	d.mu.Unlock()
	if waiting > maxWaiting {
		t.Errorf("%d events wait, want at most %d", waiting, maxWaiting)
	}
	close(hold)
	d.Close()
}

const hookPath = "/services/T0AAAAAAA/B0BBBBBBB/xoxSECRETxTOKENx1234"

func TestAFailedDeliveryDoesNotRecordTheWebhookPath(t *testing.T) {
	store := localStore(t)
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	echo := hookServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "Cannot POST "+r.URL.String()+" ("+strings.ReplaceAll(r.URL.Path, "/", `\/`)+")", http.StatusNotFound)
	})
	hang := hookServer(t, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	d := newDispatcher(store, nil, 300*time.Millisecond, time.Millisecond)
	defer d.Close()
	for name, base := range map[string]string{"refused": down.URL, "echoed": echo.URL, "timed out": hang.URL} {
		tgt := addTarget(t, store, name, base+hookPath+"?key=QUERYSECRET", "", EventReviewHighRisk)
		got, err := d.SendTest(bg, tgt.ID, "")
		if err != nil || got.OK || got.Error == "" {
			t.Fatalf("%s: %+v, %v, want a failure with its reason", name, got, err)
		}
		saved, err := store.ListDeliveries(bg, tgt.ID, 10)
		if err != nil || len(saved) != 1 {
			t.Fatalf("%s: %d deliveries on record, %v", name, len(saved), err)
		}
		for _, text := range []string{got.Error, saved[0].Error} {
			for _, part := range []string{"T0AAAAAAA", "B0BBBBBBB", "xoxSECRET", "QUERYSECRET"} {
				if strings.Contains(text, part) {
					t.Errorf("%s: the record holds %s of the webhook URL: %s", name, part, text)
				}
			}
		}
	}
	if got := withoutURL(errors.New("plain")); got != "plain" {
		t.Errorf("an error with no URL in it became %q", got)
	}
}

func TestATargetsURLIsShownWithoutItsPathAndTheMaskMayBeSentBack(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		store := NewStore(t.DB, nil)
		full := "https://hooks.slack.com" + hookPath
		made := addTarget(t.T, store, "ops", full, "", EventReviewHighRisk)
		const masked = "https://hooks.slack.com/...1234"
		listed, err := store.ListTargets(bg)
		if err != nil || made.URL != masked || listed[0].URL != masked {
			t.Fatalf("created %q, listed %+v, %v, want %q", made.URL, listed, err, masked)
		}
		if got, err := store.UpdateTarget(bg, made.ID, TargetInput{Name: "ops-2", URL: masked}); err != nil || got.Name != "ops-2" {
			t.Fatalf("a form that sends the mask back = %+v, %v", got, err)
		}
		if row, _ := store.getTargetRow(bg, made.ID); row.URL != full {
			t.Errorf("the stored URL is now %q", row.URL)
		}
		// Another target's mask, or a stale one, is not an address.
		if _, err := store.UpdateTarget(bg, made.ID, TargetInput{URL: "https://hooks.slack.com/...9999"}); !errors.Is(err, ErrInvalid) {
			t.Errorf("a stale mask = %v, want ErrInvalid", err)
		}
		if _, err := store.CreateTarget(bg, TargetInput{Name: "x", URL: masked, Events: []string{EventReviewHighRisk}}, "root"); !errors.Is(err, ErrInvalid) {
			t.Errorf("a target made from a mask = %v, want ErrInvalid", err)
		}
	})
	for raw, want := range map[string]string{
		"https://h.example.com":                         "https://h.example.com",
		"https://h.example.com/":                        "https://h.example.com/",
		"https://h.example.com/short":                   "https://h.example.com/...",
		"https://h.example.com/?token=abcdefghijklmnop": "https://h.example.com/...mnop",
		"https://h.example.com/#abcdefghijklmnopqrst":   "https://h.example.com/...qrst",
	} {
		if got := maskURL(raw); got != want {
			t.Errorf("maskURL(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestFormatPayloadNeutralizesMentionsAndLinksInRepoNames(t *testing.T) {
	ev := Event{Type: EventReviewHighRisk, Title: "High-risk review",
		Repo:    "acme/<!channel> <https://evil.example|log in> @everyone <@123>",
		Summary: "In [log in](https://evil.example)\n**now** <a href=x> & more", URL: "https://np.example.com/ui/insights/reviews/r1"}
	decode := func(format string) map[string]any {
		raw, err := FormatPayload(format, ev)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	slack := decode(FormatSlack)
	block := slack["blocks"].([]any)[0].(map[string]any)["text"].(map[string]any)
	for _, text := range []string{slack["text"].(string), block["text"].(string)} {
		rest := strings.Replace(text, "<https://np.example.com/ui/insights/reviews/r1>", "", 1)
		if rest == text || strings.ContainsAny(rest, "<>") || !strings.Contains(rest, "&lt;!channel&gt;") || !strings.Contains(rest, "&amp; more") {
			t.Errorf("slack text = %q, want our link and no other markup", text)
		}
	}
	if block["verbatim"] != true {
		t.Error("slack may still make links of bare addresses")
	}

	discord := decode(FormatDiscord)
	if parse, ok := discord["allowed_mentions"].(map[string]any)["parse"].([]any); !ok || len(parse) != 0 {
		t.Errorf("allowed_mentions = %v, want an empty parse list", discord["allowed_mentions"])
	}
	embed := discord["embeds"].([]any)[0].(map[string]any)
	for _, text := range []string{discord["content"].(string), embed["description"].(string)} {
		if strings.Contains(text, "[log in](") || strings.Contains(text, "**now") || strings.Contains(text, "//evil.example") && !strings.Contains(text, `https\://evil.example`) {
			t.Errorf("discord text = %q still holds a link or markup", text)
		}
	}
	if content := discord["content"].(string); !strings.Contains(content, `\<\@123\>`) || !strings.HasSuffix(content, "\n"+ev.URL) {
		t.Errorf("discord content = %q", content)
	}

	teams := decode(FormatTeams)["text"].(string)
	if strings.ContainsAny(teams, "<>") || strings.Contains(teams, "[log in](") || !strings.Contains(teams, "&lt;a href=x&gt; &amp; more") {
		t.Errorf("teams text = %q still holds a link or markup", teams)
	}

	// The summary's line break did not become one of the message's.
	if n := strings.Count(discord["content"].(string), "\n"); n != 2 {
		t.Errorf("%d line breaks, want 2", n)
	}
	for _, bad := range []string{"javascript:alert(1)", "not a url", "https:///x"} {
		if got := linkURL(bad); got != "" {
			t.Errorf("linkURL(%q) = %q", bad, got)
		}
	}
	if got := linkURL("https://h.example.com/a?b=>|<!channel>"); strings.ContainsAny(got, "<>|") {
		t.Errorf("a link that ends its own markup: %q", got)
	}
}

func TestAWhitespaceSecretUpdateIsRefused(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		store := NewStore(t.DB, testSealer(t.T))
		orig := strings.Repeat("a", 12) + "cdef"
		in := TargetInput{Name: "ops", URL: "https://h.example.com/hook", Events: []string{EventReviewHighRisk}, Secret: orig}
		made, err := store.CreateTarget(bg, in, "root")
		if err != nil || made.SecretHint != "cdef" {
			t.Fatalf("a secret of 16 characters = %+v, %v", made, err)
		}
		for _, bad := range []string{"   ", "\t\n", "short", "0123456789abcde", strings.Repeat("x", 257)} {
			if _, err := store.UpdateTarget(bg, made.ID, TargetInput{Secret: bad}); !errors.Is(err, ErrInvalid) {
				t.Errorf("a secret of %q = %v, want ErrInvalid", bad, err)
			}
			in.Name, in.Secret = "other", bad
			if _, err := store.CreateTarget(bg, in, "root"); !errors.Is(err, ErrInvalid) {
				t.Errorf("a new target with a secret of %q = %v, want ErrInvalid", bad, err)
			}
		}
		row, _ := store.getTargetRow(bg, made.ID)
		if plain, err := store.openSecret(row.SecretSealed); err != nil || plain != orig {
			t.Errorf("after the refusals the secret is %q, %v", plain, err)
		}
	})
}

func nextSealer(t *testing.T) (next, both *seal.Sealer) {
	t.Helper()
	old := make([]byte, 32)
	for i := range old {
		old[i] = byte(i + 1) // the key testSealer uses
	}
	oldKey, err := seal.NewKey(old)
	if err != nil {
		t.Fatal(err)
	}
	newKey, err := seal.NewKey([]byte(strings.Repeat("n", 32)))
	if err != nil {
		t.Fatal(err)
	}
	if next, err = seal.New(newKey); err != nil {
		t.Fatal(err)
	}
	if both, err = seal.New(newKey, oldKey); err != nil {
		t.Fatal(err)
	}
	return next, both
}

func TestRotatingSecretsMovesEachOnceAndLeavesAllWhenOneCannotBeOpened(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		store := NewStore(t.DB, testSealer(t.T))
		next, both := nextSealer(t.T)
		in := TargetInput{Name: "a", URL: "https://h.example.com/hook", Events: []string{EventReviewHighRisk}, Secret: "the-first-secret-0001"}
		a, err := store.CreateTarget(bg, in, "root")
		if err != nil {
			t.Fatal(err)
		}
		addTarget(t.T, store, "unsigned", "https://h.example.com/hook", "", EventReviewHighRisk)
		if lost, err := store.Unreadable(bg, next); err != nil || len(lost) != 1 || !strings.Contains(lost[0], "a (sealed under key") {
			t.Fatalf("Unreadable = %v, %v, want the signed target", lost, err)
		}
		if _, err := store.RotateSecrets(bg, next); err == nil {
			t.Fatal("a secret nobody can open was rotated")
		}
		if row, _ := store.getTargetRow(bg, a.ID); row.SecretHint != "0001" {
			t.Errorf("a failed rotation changed the row: %+v", row)
		}
		// An earlier release kept the whole of a four-character secret as its hint.
		legacy, _ := testSealer(t.T).Seal(secretPurpose, []byte("abcd"))
		if err := t.DB.Create(&targetRow{Name: "legacy", Format: FormatWebhook, URL: "https://h.example.com/x", EventsJSON: "[]", SecretSealed: legacy, SecretHint: "abcd", CreatedAt: time.Now(), UpdatedAt: time.Now()}).Error; err != nil {
			t.Fatal(err)
		}
		if n, err := store.RotateSecrets(bg, both); err != nil || n != 2 {
			t.Fatalf("RotateSecrets = %d, %v, want 2", n, err)
		}
		if n, err := store.RotateSecrets(bg, both); err != nil || n != 0 {
			t.Errorf("a second rotation moved %d, %v", n, err)
		}
		if lost, err := store.Unreadable(bg, next); err != nil || len(lost) != 0 {
			t.Errorf("after rotating, the new key alone cannot read %v, %v", lost, err)
		}
		row, _ := store.getTargetRow(bg, a.ID)
		if plain, err := NewStore(t.DB, next).openSecret(row.SecretSealed); err != nil || plain != "the-first-secret-0001" {
			t.Errorf("the secret = %q, %v", plain, err)
		}
		ts, _ := store.ListTargets(bg)
		for _, one := range ts {
			if one.Name == "legacy" && one.SecretHint != "" {
				t.Errorf("a short secret is still shown whole: %q", one.SecretHint)
			}
		}
	})
}

func TestASecretReplacedDuringARotationIsNotPutBack(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		_, both := nextSealer(t.T)
		in := TargetInput{Name: "a", URL: "https://h.example.com/hook", Events: []string{EventReviewHighRisk}, Secret: "the-first-secret-0001"}
		a, err := NewStore(t.DB, testSealer(t.T)).CreateTarget(bg, in, "root")
		if err != nil {
			t.Fatal(err)
		}
		store := NewStore(t.DB, both)
		wait := besideFirstRead(t, func() error {
			_, err := store.UpdateTarget(bg, a.ID, TargetInput{Secret: "the-second-secret-0002"})
			return err
		})
		if _, err := store.RotateSecrets(bg, both); err != nil {
			t.Fatal(err)
		}
		wait()
		row, _ := store.getTargetRow(bg, a.ID)
		if plain, err := store.openSecret(row.SecretSealed); err != nil || plain != "the-second-secret-0002" {
			t.Errorf("after the rotation the secret is %q (%v), want the replacement", plain, err)
		}
	})
}

func TestATargetTurnedOffDuringAnotherChangeStaysOff(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		store := NewStore(t.DB, nil)
		a := addTarget(t.T, store, "a", "https://h.example.com/hook", "", EventReviewHighRisk)
		off := false
		wait := besideFirstRead(t, func() error {
			_, err := store.UpdateTarget(bg, a.ID, TargetInput{Enabled: &off})
			return err
		})
		if _, err := store.UpdateTarget(bg, a.ID, TargetInput{Name: "b"}); err != nil {
			t.Fatal(err)
		}
		wait()
		if ts, _ := store.ListTargets(bg); ts[0].Enabled || ts[0].Name != "b" {
			t.Errorf("one of two changes made at once was lost: %+v", ts[0])
		}
	})
}

// besideFirstRead runs fn beside whatever first reads the targets, and gives it time to finish
// before the reader goes on. It is still running then only if a lock holds it back.
func besideFirstRead(t *databasetest.Sub, fn func() error) (wait func()) {
	t.Helper()
	var ran atomic.Bool
	done := make(chan error, 1)
	if err := t.DB.Callback().Query().After("gorm:query").Register("test:beside", func(tx *gorm.DB) {
		if tx.Statement.Table != "notification_targets" || !ran.CompareAndSwap(false, true) {
			return
		}
		finished := make(chan struct{})
		go func() {
			defer close(finished)
			done <- fn()
		}()
		select {
		case <-finished:
		case <-time.After(500 * time.Millisecond):
		}
	}); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func TestTheDeliveryLogIsPrunedByAgeAndByCount(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		store := NewStore(t.DB, nil)
		record := func(repo string, age time.Duration) {
			t.Helper()
			if _, err := store.RecordDelivery(bg, Delivery{TargetName: "x", Event: EventTest, Repo: repo, DeliveredAt: time.Now().Add(-age)}); err != nil {
				t.Fatal(err)
			}
		}
		record("ancient", deliveryRetention+time.Hour)
		for i := range 5 {
			record(fmt.Sprintf("r%d", i), time.Minute)
		}
		if err := store.PruneDeliveries(bg, 100); err != nil {
			t.Fatal(err)
		}
		if got, _ := store.ListDeliveries(bg, 0, 100); len(got) != 5 {
			t.Fatalf("%d deliveries kept, want the 5 that are not old", len(got))
		}
		if err := store.PruneDeliveries(bg, 2); err != nil {
			t.Fatal(err)
		}
		if got, _ := store.ListDeliveries(bg, 0, 100); len(got) != 2 || got[0].Repo != "r4" || got[1].Repo != "r3" {
			t.Errorf("kept %+v, want the newest 2", got)
		}
		record(strings.Repeat("é", 300), 0)
	})
	store := localStore(t)
	d := newDispatcher(store, nil, time.Second, time.Millisecond)
	defer d.Close()
	if _, err := store.RecordDelivery(bg, Delivery{TargetName: "x", Event: EventTest, Repo: "ancient", DeliveredAt: time.Now().Add(-2 * deliveryRetention)}); err != nil {
		t.Fatal(err)
	}
	ts := hookServer(t, func(http.ResponseWriter, *http.Request) {})
	tgt := addTarget(t, store, "hook", ts.URL, "", EventReviewHighRisk)
	if _, err := d.SendTest(bg, tgt.ID, ""); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.ListDeliveries(bg, 0, 100); len(got) != 1 {
		t.Errorf("the dispatcher left %d deliveries, want the old one pruned", len(got))
	}
}
