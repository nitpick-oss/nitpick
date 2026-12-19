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
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	deliveryTimeout   = 10 * time.Second
	dispatchQueueSize = 128
	maxRespBodyBytes  = 4096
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
}

// Dispatcher asynchronously delivers events to matching targets and exposes
// synchronous test delivery for the admin UI.
type Dispatcher struct {
	store  *Store
	client *http.Client
	log    *slog.Logger

	queue  chan Event
	stop   chan struct{}
	wg     sync.WaitGroup
	closed sync.Once
}

// NewDispatcher builds a Dispatcher backed by store and starts its background
// delivery worker. Call Close on server shutdown to stop accepting new events
// and wait for any in-flight delivery to finish.
func NewDispatcher(store *Store, log *slog.Logger) *Dispatcher {
	if log == nil {
		log = slog.Default()
	}
	d := &Dispatcher{
		store:  store,
		client: newSafeClient(store.allowPrivate),
		log:    log,
		queue:  make(chan Event, dispatchQueueSize),
		stop:   make(chan struct{}),
	}
	d.wg.Add(1)
	go d.run()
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

// Emit enqueues ev for asynchronous delivery. If the queue is full or the
// dispatcher is shutting down, the event is dropped rather than blocking the
// caller (for example, review ingestion).
func (d *Dispatcher) Emit(ev Event) {
	if ev.OccurredAt.IsZero() {
		ev.OccurredAt = d.store.now()
	}
	select {
	case <-d.stop:
		return
	default:
	}
	select {
	case d.queue <- ev:
	default:
		d.log.Warn("notify: dispatch queue full, dropping event", "event", ev.Type, "repo", ev.Repo)
	}
}

func (d *Dispatcher) run() {
	defer d.wg.Done()
	for {
		select {
		case <-d.stop:
			return
		case ev := <-d.queue:
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			d.deliverAll(ctx, ev)
			cancel()
		}
	}
}

func (d *Dispatcher) deliverAll(ctx context.Context, ev Event) {
	rows, err := d.store.enabledTargetRows(ctx)
	if err != nil {
		d.log.Error("notify: load enabled targets", "error", err)
		return
	}
	for _, row := range rows {
		t := targetOf(row)
		if !subscribes(t.Events, ev.Type) || !MatchRepo(t.RepoFilter, ev.Repo) {
			continue
		}
		rec := d.deliverOne(ctx, row, ev)
		if _, err := d.store.RecordDelivery(ctx, rec); err != nil {
			d.log.Error("notify: record delivery", "target", row.Name, "error", err)
		}
	}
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
	rec := d.deliverOne(ctx, row, ev)
	saved, rerr := d.store.RecordDelivery(ctx, rec)
	if rerr != nil {
		return rec, rerr
	}
	return saved, nil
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
		out.Error = err.Error()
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
		out.Error = err.Error()
		return out
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxRespBodyBytes))
	out.StatusCode = resp.StatusCode
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		out.OK = true
		return out
	}
	msg := strings.TrimSpace(string(body))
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

// FormatPayload renders ev in the wire format expected by webhook, Slack,
// Discord, or Microsoft Teams endpoints.
func FormatPayload(format string, ev Event) ([]byte, error) {
	text := ev.Title
	if ev.Repo != "" {
		text = fmt.Sprintf("[%s] %s", ev.Repo, ev.Title)
	}
	if ev.Summary != "" {
		text += "\n" + ev.Summary
	}
	if ev.URL != "" {
		text += "\n" + ev.URL
	}
	switch format {
	case FormatSlack:
		return json.Marshal(map[string]any{
			"text": text,
			"blocks": []map[string]any{
				{
					"type": "section",
					"text": map[string]string{"type": "mrkdwn", "text": text},
				},
			},
		})
	case FormatDiscord:
		embed := map[string]any{
			"title":       ev.Title,
			"description": ev.Summary,
			"color":       0xd97706,
		}
		if ev.URL != "" {
			embed["url"] = ev.URL
		}
		if ev.Repo != "" {
			embed["footer"] = map[string]string{"text": ev.Repo + " · " + ev.Type}
		}
		return json.Marshal(map[string]any{
			"content": text,
			"embeds":  []map[string]any{embed},
		})
	case FormatTeams:
		card := map[string]any{
			"@type":      "MessageCard",
			"@context":   "http://schema.org/extensions",
			"summary":    ev.Title,
			"themeColor": "D97706",
			"title":      ev.Title,
			"text":       text,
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
			if ip == nil || isPrivateIP(ip) {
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
