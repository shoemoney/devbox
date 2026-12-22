package alert

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// Webhook formats.
const (
	FormatJSON  = "json"
	FormatSlack = "slack"
	FormatNtfy  = "ntfy"
	FormatKuma  = "kuma"
)

// Formats lists the accepted --alert-format values.
var Formats = []string{FormatJSON, FormatSlack, FormatNtfy, FormatKuma}

const (
	queueSize   = 64
	sendTimeout = 10 * time.Second
)

// Webhook is a destination. Its URL is a secret, so it is unexported and every
// error describes the failure without it.
type Webhook struct {
	url    string
	Format string
}

// String keeps the URL out of logs and %v.
func (w Webhook) String() string   { return w.Format + " webhook (URL hidden)" }
func (w Webhook) GoString() string { return w.String() }

// ParseWebhook checks a URL and picks its format when format is empty.
func ParseWebhook(raw, format string) (Webhook, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return Webhook{}, errors.New("the webhook URL (hidden) is not a full http:// or https:// address")
	}
	if format == "" {
		host := strings.ToLower(u.Hostname())
		switch {
		case host == "hooks.slack.com":
			format = FormatSlack
		case host == "ntfy.sh" || strings.HasPrefix(host, "ntfy."):
			format = FormatNtfy
		case strings.Contains(u.Path, "/api/push/"):
			format = FormatKuma
		default:
			format = FormatJSON
		}
	}
	if !slices.Contains(Formats, format) {
		return Webhook{}, fmt.Errorf("unknown alert format %q; use one of %s", format, strings.Join(Formats, ", "))
	}
	return Webhook{url: raw, Format: format}, nil
}

// SendError is a delivery failure that is safe to print.
type SendError struct {
	Status int // 0 = no HTTP answer
	Reason string
}

func (e *SendError) Error() string { return e.Reason }

// Retry reports whether trying again could help.
func (e *SendError) Retry() bool {
	return e.Status == 0 || e.Status >= 500 || e.Status == http.StatusTooManyRequests || e.Status == http.StatusRequestTimeout
}

// NewHTTPClient never follows redirects: a redirect could hand the message to
// another host, and would turn a POST into a GET.
func NewHTTPClient() *http.Client {
	return &http.Client{Timeout: sendTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// Send delivers one message once.
func Send(ctx context.Context, hc *http.Client, w Webhook, m Message) error {
	req, err := request(ctx, w, m)
	if err != nil {
		return &SendError{Status: http.StatusBadRequest, Reason: "the request could not be built"}
	}
	req.Header.Set("User-Agent", "devbox-hub")
	resp, err := hc.Do(req)
	if err != nil {
		return &SendError{Reason: reason(err)}
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return &SendError{Status: resp.StatusCode, Reason: fmt.Sprintf("the server answered with a redirect (HTTP %d), which is not followed", resp.StatusCode)}
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return &SendError{Status: resp.StatusCode, Reason: fmt.Sprintf("the server answered HTTP %d", resp.StatusCode)}
	}
	return nil
}

// reason names a transport failure without quoting err, which holds the URL.
func reason(err error) string {
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var unknown x509.UnknownAuthorityError
	var timeout net.Error
	switch {
	case errors.As(err, &dns):
		return "the host name could not be resolved"
	case errors.As(err, &cert), errors.As(err, &unknown):
		return "the TLS certificate was not accepted"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "the connection was refused"
	case errors.As(err, &timeout) && timeout.Timeout():
		return "the request timed out"
	}
	return "the server could not be reached"
}

// Text renders a message's title and one line per incident.
func Text(m Message) (title, body string) {
	n := len(m.Incidents)
	plural := func(one, many string) string {
		if n == 1 {
			return one
		}
		return fmt.Sprintf("%d %s", n, many)
	}
	switch m.Event {
	case EventTest:
		return "devbox: test alert", "This is a test from devbox-hub. Alerts will arrive here."
	case EventRecovery:
		title = "devbox: " + plural("recovered", "recovered")
	case EventAlert:
		title = "devbox: " + plural("problem", "problems")
	default:
		n = len(m.Active)
		if n == 0 {
			return "devbox: all clear", "OK"
		}
		title = "devbox: " + plural("problem", "problems")
	}
	list := m.Incidents
	if m.Event == EventHeartbeat {
		list = m.Active
	}
	var lines []string
	for i, in := range list {
		if i == 20 {
			lines = append(lines, fmt.Sprintf("and %d more", len(list)-i))
			break
		}
		line := in.Message
		if in.Device != "" {
			line = in.DeviceName + " " + line
		}
		if m.Event == EventRecovery {
			line = "resolved: " + line
		}
		lines = append(lines, line)
	}
	return title, strings.Join(lines, "\n")
}

func request(ctx context.Context, w Webhook, m Message) (*http.Request, error) {
	title, body := Text(m)
	post := func(contentType string, b []byte) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.url, bytes.NewReader(b))
		if err == nil {
			req.Header.Set("Content-Type", contentType)
		}
		return req, err
	}
	switch w.Format {
	case FormatSlack:
		esc := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
		b, err := json.Marshal(map[string]string{"text": esc.Replace(title + "\n" + body)})
		if err != nil {
			return nil, err
		}
		return post("application/json", b)
	case FormatNtfy:
		req, err := post("text/plain; charset=utf-8", []byte(body))
		if err != nil {
			return nil, err
		}
		priority, tags := "high", "warning"
		if m.Event != EventAlert {
			priority, tags = "default", "white_check_mark"
		}
		req.Header.Set("Title", title)
		req.Header.Set("Priority", priority)
		req.Header.Set("Tags", tags)
		return req, nil
	case FormatKuma:
		u, err := url.Parse(w.url)
		if err != nil {
			return nil, err
		}
		status, msg := "up", "OK"
		if len(m.Active) > 0 {
			status = "down"
			_, msg = Text(Message{Event: EventHeartbeat, Active: m.Active})
		}
		if m.Event == EventTest {
			msg = "devbox test"
		}
		q := u.Query()
		q.Set("status", status)
		q.Set("msg", Clean(msg, 250))
		u.RawQuery = q.Encode()
		return http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	}
	incidents := m.Incidents
	if incidents == nil {
		incidents = []Incident{}
	}
	b, err := json.Marshal(map[string]any{"source": "devbox-hub", "event": m.Event, "title": title, "message": body, "incidents": incidents})
	if err != nil {
		return nil, err
	}
	return post("application/json", b)
}

// Notifier delivers messages in the background: one bounded queue per webhook,
// so a dead destination delays neither the others nor the hub.
type Notifier struct {
	hc      *http.Client
	backoff []time.Duration
	logf    func(string, ...any)
	hooks   []Webhook
	queues  []chan Message
}

// NewNotifier starts the delivery workers; they stop with ctx. hc and backoff
// may be nil.
func NewNotifier(ctx context.Context, hooks []Webhook, hc *http.Client, backoff []time.Duration, logf func(string, ...any)) *Notifier {
	if hc == nil {
		hc = NewHTTPClient()
	}
	if backoff == nil {
		backoff = []time.Duration{2 * time.Second, 10 * time.Second, time.Minute}
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	n := &Notifier{hc: hc, backoff: backoff, logf: logf, hooks: hooks}
	for i := range hooks {
		q := make(chan Message, queueSize)
		n.queues = append(n.queues, q)
		go n.run(ctx, i, q)
	}
	return n
}

// Notify queues a message and never blocks; a full queue drops its oldest.
func (n *Notifier) Notify(m Message) {
	if done := m.Done; done != nil {
		// One success settles it; failure only once every webhook has given up.
		var left atomic.Int64
		var settled atomic.Bool
		left.Store(int64(len(n.queues)))
		m.Done = func(ok bool) {
			if (ok || left.Add(-1) == 0) && settled.CompareAndSwap(false, true) {
				done(ok)
			}
		}
		if len(n.queues) == 0 {
			done(false)
		}
	}
	for i, q := range n.queues {
		if m.Event == EventHeartbeat && n.hooks[i].Format != FormatKuma {
			continue
		}
		for {
			select {
			case q <- m:
			default:
				select {
				case old := <-q:
					if old.Done != nil {
						old.Done(false)
					}
					n.logf("alert webhook %d: queue full, dropped the oldest message", i+1)
				default:
				}
				continue
			}
			break
		}
	}
}

func (n *Notifier) run(ctx context.Context, i int, q chan Message) {
	for {
		select {
		case <-ctx.Done():
			return
		case m := <-q:
			n.deliver(ctx, i, m)
		}
	}
}

func (n *Notifier) deliver(ctx context.Context, i int, m Message) {
	w := n.hooks[i]
	for attempt := 0; ; attempt++ {
		err := Send(ctx, n.hc, w, m)
		if err == nil && m.Done != nil {
			m.Done(true)
		}
		if err == nil || ctx.Err() != nil {
			return
		}
		var se *SendError
		if m.Event == EventHeartbeat || attempt >= len(n.backoff) || (errors.As(err, &se) && !se.Retry()) {
			if m.Done != nil {
				m.Done(false)
			}
			n.logf("alert webhook %d (%s): %s not delivered: %v. Options: 1) run devbox-hub alert test --webhook <url> (recommended); 2) check the receiving service; 3) remove --alert-webhook.", i+1, w.Format, m.Event, err)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(n.backoff[attempt]):
		}
	}
}
