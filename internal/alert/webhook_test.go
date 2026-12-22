package alert

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const secret = "s3cr3t-token-path"

var msg = Message{Event: EventAlert, Incidents: []Incident{{Kind: KindOffline, Device: "d", DeviceName: "<box>", Message: "has been offline"}}}

func TestFormatDetection(t *testing.T) {
	for url, want := range map[string]string{
		"https://hooks.slack.com/services/T/B/x":   FormatSlack,
		"https://ntfy.sh/topic":                    FormatNtfy,
		"https://ntfy.example.com/topic":           FormatNtfy,
		"http://kuma.example.com/api/push/abc?x=1": FormatKuma,
		"https://example.com/hook":                 FormatJSON,
	} {
		if w, err := ParseWebhook(url, ""); err != nil || w.Format != want {
			t.Errorf("%s: %v %v", url, w.Format, err)
		}
	}
}

func TestPayloads(t *testing.T) {
	var method, body, query string
	var header http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		method, body, query, header = r.Method, string(b), r.URL.RawQuery, r.Header
	}))
	defer srv.Close()
	send := func(format string, m Message) {
		t.Helper()
		w, err := ParseWebhook(srv.URL+"/x?keep=1", format)
		if err != nil {
			t.Fatal(err)
		}
		if err := Send(context.Background(), NewHTTPClient(), w, m); err != nil {
			t.Fatal(err)
		}
	}
	send(FormatJSON, msg)
	var got struct {
		Event, Title, Message string
		Incidents             []Incident
	}
	if json.Unmarshal([]byte(body), &got) != nil || got.Event != "alert" || len(got.Incidents) != 1 {
		t.Fatal(body)
	}
	send(FormatSlack, msg)
	var slack struct{ Text string }
	if json.Unmarshal([]byte(body), &slack) != nil || !strings.Contains(slack.Text, "&lt;box&gt; has been offline") {
		t.Fatal(body)
	}
	send(FormatNtfy, msg)
	if header.Get("Title") == "" || header.Get("Priority") != "high" || body != "<box> has been offline" {
		t.Fatal(header, body)
	}
	m := msg
	m.Active = m.Incidents
	send(FormatKuma, m)
	if method != "GET" || !strings.Contains(query, "status=down") || !strings.Contains(query, "keep=1") {
		t.Fatal(method, query)
	}
	send(FormatKuma, Message{Event: EventRecovery})
	if !strings.Contains(query, "status=up") {
		t.Fatal(query)
	}
}

type logs struct {
	mu sync.Mutex
	s  []string
}

func (l *logs) f(f string, a ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.s = append(l.s, fmt.Sprintf(f, a...))
}
func (l *logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.s, "\n")
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timed out waiting for " + what)
		}
	}
}

func TestRetryAndDeadWebhook(t *testing.T) {
	var flaky, rejected atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/flaky") {
			if flaky.Add(1) < 3 {
				w.WriteHeader(500)
			}
			return
		}
		rejected.Add(1)
		w.WriteHeader(404)
	}))
	defer srv.Close()
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	var hooks []Webhook
	for _, u := range []string{dead.URL, srv.URL + "/flaky/", srv.URL + "/gone/"} {
		w, err := ParseWebhook(u+"/"+secret, "")
		if err != nil {
			t.Fatal(err)
		}
		hooks = append(hooks, w)
	}
	var l logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n := NewNotifier(ctx, hooks, nil, []time.Duration{time.Millisecond, time.Millisecond}, l.f)
	n.Notify(msg)
	waitFor(t, "failures logged", func() bool { return strings.Count(l.String(), "not delivered") == 2 && flaky.Load() == 3 })
	if rejected.Load() != 1 {
		t.Fatal("a 404 must not be retried:", rejected.Load())
	}
	for _, hidden := range []string{secret, "127.0.0.1", "http://"} {
		if strings.Contains(l.String(), hidden) {
			t.Fatalf("log leaks %q: %s", hidden, l.String())
		}
	}
}

func TestNotifyNeverBlocks(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	w, _ := ParseWebhook(srv.URL, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var l logs
	n := NewNotifier(ctx, []Webhook{w}, nil, []time.Duration{}, l.f)
	done := make(chan struct{})
	go func() {
		for range queueSize * 3 {
			n.Notify(msg)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Notify blocked")
	}
	if !strings.Contains(l.String(), "queue full") {
		t.Fatal(l.String())
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	var reached atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Store(true) }))
	defer other.Close()
	srv := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer srv.Close()
	w, _ := ParseWebhook(srv.URL+"/"+secret, "")
	err := Send(context.Background(), NewHTTPClient(), w, msg)
	var se *SendError
	if !errors.As(err, &se) || se.Status != 307 || se.Retry() || reached.Load() {
		t.Fatal(err, reached.Load())
	}
}

func TestURLRedaction(t *testing.T) {
	w, _ := ParseWebhook("http://user:"+secret+"@unresolvable.invalid/"+secret+"?token="+secret, "")
	for _, s := range []string{w.String(), fmt.Sprintf("%v %+v %#v", w, w, []Webhook{w})} {
		if strings.Contains(s, secret) {
			t.Fatal(s)
		}
	}
	err := Send(context.Background(), NewHTTPClient(), w, msg)
	if err == nil || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "invalid") {
		t.Fatal(err)
	}
	for _, raw := range []string{"://" + secret, "ftp://" + secret, "http://[" + secret} {
		if _, err := ParseWebhook(raw, ""); err == nil || strings.Contains(err.Error(), secret) {
			t.Fatal(raw, err)
		}
	}
}
