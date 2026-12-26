package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"

	"github.com/nitpick-oss/nitpick/internal/server/gateway/privateip"
)

const (
	// deliveryTimeout bounds one delivery to one target.
	deliveryTimeout = 10 * time.Second
	// storeTimeout bounds each read of the targets and each write of a delivery.
	storeTimeout = 5 * time.Second
	// dispatchWorkers is how many events are delivered at once, and targetsAtOnce how many targets
	// of one event.
	dispatchWorkers = 4
	targetsAtOnce   = 4
	// maxWaiting bounds the events held. A repository holds at most one of each type.
	maxWaiting = 128
	// laneInterval is the least time between two events of one type about one repository. What
	// arrives in between is delivered as one.
	laneInterval = 5 * time.Second
	// pruneEvery is how many deliveries are recorded between two prunings of the log.
	pruneEvery       = 100
	maxRespBodyBytes = 4096
)

// Event is one structured notification emitted by the server.
type Event struct {
	Type       string         `json:"event"`
	OccurredAt time.Time      `json:"occurred_at"`
	Repo       string         `json:"repo,omitempty"`
	Title      string         `json:"title"`
	Summary    string         `json:"summary"`
	URL        string         `json:"url,omitempty"`
	Details    map[string]any `json:"details,omitempty"`
	// Merged is how many earlier events of this type and repository this one stands for. They came
	// faster than they are sent, and are not delivered on their own.
	Merged int `json:"merged,omitempty"`
}

// lane is the events of one type about one repository. They take turns, so a repository that
// reports without end keeps a few workers busy and never the place of another repository's alert.
type lane struct {
	pending *Event
	busy    bool
}

type laneKey struct{ repo, event string }

// Dispatcher asynchronously delivers events to matching targets and exposes
// synchronous test delivery for the admin UI.
type Dispatcher struct {
	store  *Store
	client *http.Client
	log    *slog.Logger

	timeout  time.Duration
	interval time.Duration

	mu      sync.Mutex
	lanes   map[laneKey]*lane
	waiting int
	// ready holds the lanes with an event to deliver, each once. It has room for every event that
	// may wait, so a send on it never blocks.
	ready chan laneKey

	recorded atomic.Int64
	stop     chan struct{}
	wg       sync.WaitGroup
	closed   sync.Once
}

// NewDispatcher builds a Dispatcher backed by store and starts its background
// delivery workers. Call Close on server shutdown to stop accepting new events
// and wait for any in-flight delivery to finish.
func NewDispatcher(store *Store, log *slog.Logger) *Dispatcher {
	return newDispatcher(store, log, deliveryTimeout, laneInterval)
}

func newDispatcher(store *Store, log *slog.Logger, timeout, interval time.Duration) *Dispatcher {
	if log == nil {
		log = slog.Default()
	}
	d := &Dispatcher{
		store:    store,
		client:   newSafeClient(store.allowPrivate),
		log:      log,
		timeout:  timeout,
		interval: interval,
		lanes:    map[laneKey]*lane{},
		ready:    make(chan laneKey, maxWaiting),
		stop:     make(chan struct{}),
	}
	for range dispatchWorkers {
		d.wg.Add(1)
		go d.run()
	}
	return d
}

// Store returns the underlying target and delivery store.
func (d *Dispatcher) Store() *Store { return d.store }

// Close stops accepting new events and waits for in-flight deliveries to finish.
func (d *Dispatcher) Close() {
	d.closed.Do(func() {
		close(d.stop)
	})
	d.wg.Wait()
}

func (d *Dispatcher) stopped() bool {
	select {
	case <-d.stop:
		return true
	default:
		return false
	}
}

// Emit takes ev for asynchronous delivery and never blocks the caller (for example, review
// ingestion). An event that arrives while one of its type and repository still waits takes that
// one's place and says how many it stands for. One that finds too many repositories waiting, or
// the dispatcher shutting down, is dropped.
func (d *Dispatcher) Emit(ev Event) {
	if ev.OccurredAt.IsZero() {
		ev.OccurredAt = d.store.now()
	}
	if d.stopped() {
		return
	}
	key := laneKey{repo: strings.ToLower(ev.Repo), event: ev.Type}
	d.mu.Lock()
	l := d.lanes[key]
	if l != nil && l.pending != nil {
		ev.Merged = l.pending.Merged + 1
		l.pending = &ev
		d.mu.Unlock()
		return
	}
	if d.waiting >= maxWaiting {
		d.mu.Unlock()
		d.log.Warn("notify: too many events waiting, dropping one", "event", ev.Type, "repo", ev.Repo)
		return
	}
	if l == nil {
		l = &lane{}
		d.lanes[key] = l
	}
	l.pending = &ev
	d.waiting++
	ready := !l.busy
	d.mu.Unlock()
	if ready {
		d.ready <- key
	}
}

func (d *Dispatcher) run() {
	defer d.wg.Done()
	for {
		select {
		case <-d.stop:
			return
		case key := <-d.ready:
			d.deliverAll(d.take(key))
			time.AfterFunc(d.interval, func() { d.release(key) })
		}
	}
}

// take removes a lane's event and holds the lane, so the next one waits for release.
func (d *Dispatcher) take(key laneKey) Event {
	d.mu.Lock()
	defer d.mu.Unlock()
	l := d.lanes[key]
	ev := *l.pending
	l.pending, l.busy = nil, true
	d.waiting--
	if ev.Merged > 0 {
		ev.Summary = strings.TrimSpace(fmt.Sprintf("%s (and %d earlier like it)", ev.Summary, ev.Merged))
	}
	return ev
}

// release lets a lane's next event through, or forgets a lane that has none.
func (d *Dispatcher) release(key laneKey) {
	d.mu.Lock()
	l := d.lanes[key]
	l.busy = false
	if l.pending == nil {
		delete(d.lanes, key)
		d.mu.Unlock()
		return
	}
	d.mu.Unlock()
	d.ready <- key
}

// deliverAll sends ev to every target that wants it. Each has its own time to answer in, and
// several are sent to at once, so one that hangs costs the others nothing.
func (d *Dispatcher) deliverAll(ev Event) {
	ctx, cancel := context.WithTimeout(context.Background(), storeTimeout)
	rows, err := d.store.enabledTargetRows(ctx)
	cancel()
	if err != nil {
		d.log.Error("notify: load enabled targets", "error", err)
		return
	}
	slots := make(chan struct{}, targetsAtOnce)
	var sending sync.WaitGroup
	defer sending.Wait()
	for _, row := range rows {
		t := targetOf(row)
		if !subscribes(t.Events, ev.Type) || !MatchRepo(t.RepoFilter, ev.Repo) {
			continue
		}
		slots <- struct{}{}
		if d.stopped() {
			return
		}
		sending.Add(1)
		go func() {
			defer sending.Done()
			defer func() { <-slots }()
			if _, err := d.deliverAndRecord(context.Background(), row, ev); err != nil {
				d.log.Error("notify: record delivery", "target", row.Name, "error", err)
			}
		}()
	}
}

// deliverAndRecord makes one delivery and writes down how it went. The write has time of its own: a
// delivery that used all of ctx, or whose caller left, is the one most worth a record.
func (d *Dispatcher) deliverAndRecord(ctx context.Context, row targetRow, ev Event) (Delivery, error) {
	sendCtx, cancel := context.WithTimeout(ctx, d.timeout)
	rec := d.deliverOne(sendCtx, row, ev)
	cancel()
	ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	saved, err := d.store.RecordDelivery(ctx, rec)
	if err != nil {
		return rec, err
	}
	if d.recorded.Add(1)%pruneEvery == 1 {
		if err := d.store.PruneDeliveries(ctx, maxDeliveries); err != nil {
			d.log.Error("notify: prune the delivery log", "error", err)
		}
	}
	return saved, nil
}

// SendTest synchronously sends a test event to targetID, records the delivery,
// and returns the delivery outcome.
func (d *Dispatcher) SendTest(ctx context.Context, targetID uint, publicURL string) (Delivery, error) {
	row, err := d.store.getTargetRow(ctx, targetID)
	if err != nil {
		return Delivery{}, err
	}
	ev := Event{
		Type:       EventTest,
		OccurredAt: d.store.now(),
		Title:      "nitpick test notification",
		Summary:    "This is a test notification from nitpick-server confirming webhook delivery.",
		URL:        strings.TrimRight(strings.TrimSpace(publicURL), "/"),
	}
	return d.deliverAndRecord(ctx, row, ev)
}

// withoutURL is what went wrong with a request, less the address: a *url.Error repeats all of it, and
// for a chat service the path is the credential.
func withoutURL(err error) string {
	var ue *url.Error
	for errors.As(err, &ue) {
		err = ue.Err
	}
	return err.Error()
}

// scrub takes the parts of a webhook URL out of what its server said, since an error page commonly
// repeats the path it was asked for.
func scrub(said, webhook string) string {
	u, err := url.Parse(webhook)
	if err != nil {
		return ""
	}
	parts := append(strings.Split(u.Path, "/"), strings.Split(u.EscapedPath(), "/")...)
	for _, values := range u.Query() {
		parts = append(parts, values...)
	}
	parts = append(parts, strings.FieldsFunc(u.RawQuery, func(r rune) bool { return r == '&' || r == '=' })...)
	parts = append(parts, u.Fragment)
	// The longest go first, so a part that is within another does not leave the rest of it behind.
	slices.SortFunc(parts, func(a, b string) int { return len(b) - len(a) })
	for _, p := range parts {
		if len(p) >= 4 {
			said = strings.ReplaceAll(said, p, "***")
		}
	}
	return said
}

func (d *Dispatcher) deliverOne(ctx context.Context, row targetRow, ev Event) Delivery {
	start := time.Now()
	out := Delivery{
		TargetID:    row.ID,
		TargetName:  row.Name,
		Event:       ev.Type,
		Repo:        ev.Repo,
		DeliveredAt: d.store.now(),
	}
	if err := ValidateTargetURL(row.URL, d.store.allowPrivate); err != nil {
		out.Error = err.Error()
		out.DurationMS = time.Since(start).Milliseconds()
		return out
	}
	payload, err := FormatPayload(row.Format, ev)
	if err != nil {
		out.Error = err.Error()
		out.DurationMS = time.Since(start).Milliseconds()
		return out
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, row.URL, bytes.NewReader(payload))
	if err != nil {
		out.Error = withoutURL(err)
		out.DurationMS = time.Since(start).Milliseconds()
		return out
	}
	ts := ev.OccurredAt.UTC().Unix()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "nitpick-server-webhook")
	req.Header.Set("X-Nitpick-Event", ev.Type)
	req.Header.Set("X-Nitpick-Timestamp", strconv.FormatInt(ts, 10))
	if row.SecretSealed != "" {
		secret, serr := d.store.openSecret(row.SecretSealed)
		if serr != nil {
			out.Error = serr.Error()
			out.DurationMS = time.Since(start).Milliseconds()
			return out
		}
		req.Header.Set("X-Nitpick-Signature-256", SignPayload(secret, ts, payload))
	}

	resp, err := d.client.Do(req)
	out.DurationMS = time.Since(start).Milliseconds()
	if err != nil {
		out.Error = withoutURL(err)
		return out
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxRespBodyBytes))
	out.StatusCode = resp.StatusCode
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		out.OK = true
		return out
	}
	msg := strings.TrimSpace(scrub(string(body), row.URL))
	if msg == "" {
		msg = http.StatusText(resp.StatusCode)
	}
	out.Error = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, msg)
	return out
}

// SignPayload returns the X-Nitpick-Signature-256 header value for a webhook
// delivery: "sha256=<hex(HMAC-SHA256(secret, '<ts>.<body>'))>".
func SignPayload(secret string, ts int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10)))
	mac.Write([]byte("."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// oneLine replaces control characters with spaces, so a name cannot add lines of its own.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

// slackText escapes the three characters Slack reads as markup. Every mention, link and channel
// reference begins with one.
var slackText = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// markdownText escapes what Markdown reads as markup. The colon and the at sign are not markup, but a
// bare address or a mention is made into a link without any.
var markdownText = strings.NewReplacer(`\`, `\\`, "`", "\\`", "*", `\*`, "_", `\_`, "~", `\~`, "|", `\|`, "[", `\[`, "]", `\]`,
	"(", `\(`, ")", `\)`, "<", `\<`, ">", `\>`, "#", `\#`, "@", `\@`, ":", `\:`)

// teamsText is markdownText for a card, whose text may hold HTML as well.
func teamsText(s string) string {
	return strings.NewReplacer(`\<`, "&lt;", `\>`, "&gt;", "&", "&amp;").Replace(markdownText.Replace(s))
}

// linkURL is a URL as it may stand beside markup, and "" for anything that is not a web address.
func linkURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	return strings.NewReplacer("<", "%3C", ">", "%3E", "|", "%7C", "(", "%28", ")", "%29", " ", "%20", `"`, "%22", "`", "%60", "*", "%2A").Replace(u.String())
}

// message is the text of an event with everything a reporter wrote passed through escape.
func message(ev Event, escape func(string) string, link string) string {
	text := escape(oneLine(ev.Title))
	if ev.Repo != "" {
		text = escape("["+oneLine(ev.Repo)+"]") + " " + text
	}
	if ev.Summary != "" {
		text += "\n" + escape(oneLine(ev.Summary))
	}
	if link != "" {
		text += "\n" + link
	}
	return text
}

// FormatPayload renders ev in the wire format expected by webhook, Slack,
// Discord, or Microsoft Teams endpoints. A repository's name comes from whoever reported the
// review, so in a chat message it is only ever text: it cannot mention a channel or make a link.
func FormatPayload(format string, ev Event) ([]byte, error) {
	link := linkURL(ev.URL)
	switch format {
	case FormatSlack:
		blockLink := ""
		if link != "" {
			blockLink = "<" + slackText.Replace(link) + ">"
		}
		return json.Marshal(map[string]any{
			"text": message(ev, slackText.Replace, blockLink),
			"blocks": []map[string]any{
				{
					"type": "section",
					// verbatim stops Slack from making links of bare addresses and names.
					"text": map[string]any{"type": "mrkdwn", "verbatim": true, "text": message(ev, slackText.Replace, blockLink)},
				},
			},
		})
	case FormatDiscord:
		embed := map[string]any{
			"title":       markdownText.Replace(oneLine(ev.Title)),
			"description": markdownText.Replace(oneLine(ev.Summary)),
			"color":       0xd97706,
		}
		if link != "" {
			embed["url"] = link
		}
		if ev.Repo != "" {
			// A footer is shown as it is written, with no markup read from it.
			embed["footer"] = map[string]string{"text": oneLine(ev.Repo) + " · " + ev.Type}
		}
		return json.Marshal(map[string]any{
			"content":          message(ev, markdownText.Replace, link),
			"embeds":           []map[string]any{embed},
			"allowed_mentions": map[string]any{"parse": []string{}},
		})
	case FormatTeams:
		card := map[string]any{
			"@type":      "MessageCard",
			"@context":   "http://schema.org/extensions",
			"summary":    oneLine(ev.Title),
			"themeColor": "D97706",
			"title":      teamsText(oneLine(ev.Title)),
			"text":       message(ev, teamsText, link),
		}
		return json.Marshal(card)
	default:
		return json.Marshal(ev)
	}
}

// MatchRepo reports whether repo satisfies an optional filter (empty matches
// everything, "org/*" matches any repo under org/, otherwise exact match).
func MatchRepo(filter, repo string) bool {
	filter = strings.TrimSpace(filter)
	if filter == "" {
		return true
	}
	repo = strings.TrimSpace(repo)
	if prefix, ok := strings.CutSuffix(filter, "*"); ok {
		return strings.HasPrefix(strings.ToLower(repo), strings.ToLower(prefix))
	}
	return strings.EqualFold(filter, repo)
}

func subscribes(events []string, eventType string) bool {
	for _, e := range events {
		if e == eventType {
			return true
		}
	}
	return false
}

func newSafeClient(allowPrivate bool) *http.Client {
	dialer := &net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	if !allowPrivate {
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return errors.New("refused webhook connection: invalid address")
			}
			ip := net.ParseIP(host)
			if ip == nil || privateip.Is(ip) {
				return errors.New("refused webhook connection to private or link-local address")
			}
			return nil
		}
	}
	return &http.Client{
		Timeout: deliveryTimeout,
		Transport: &http.Transport{
			DialContext:         dialer.DialContext,
			ForceAttemptHTTP2:   true,
			TLSHandshakeTimeout: 5 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
