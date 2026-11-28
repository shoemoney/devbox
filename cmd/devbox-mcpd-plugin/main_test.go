package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	mcpdpluginsv1 "github.com/mozilla-ai/mcpd-plugins-sdk-go/pkg/plugins/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

func clientFor(t *testing.T, p *auditPlugin) mcpdpluginsv1.PluginClient {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	mcpdpluginsv1.RegisterPluginServer(server, p)
	go func() { _ = server.Serve(listener) }()
	conn, err := grpc.NewClient("passthrough:///plugin", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(); server.Stop(); listener.Close() })
	return mcpdpluginsv1.NewPluginClient(conn)
}

func TestSDKLifecycleAndTelemetry(t *testing.T) {
	var logs bytes.Buffer
	stopped := false
	p := &auditPlugin{version: "v2.3.0", output: &logs, stop: func() { stopped = true }}
	client := clientFor(t, p)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	empty := &emptypb.Empty{}
	metadata, err := client.GetMetadata(ctx, empty)
	if err != nil || metadata.GetName() != "devbox-mcpd-plugin" || metadata.GetVersion() != "v2.3.0" || !strings.Contains(metadata.GetDescription(), "audit") {
		t.Fatalf("metadata: %v %v", metadata, err)
	}
	caps, err := client.GetCapabilities(ctx, empty)
	if err != nil || len(caps.GetFlows()) != 1 || caps.Flows[0] != mcpdpluginsv1.FlowRequest {
		t.Fatalf("capabilities: %v %v", caps, err)
	}
	if _, err := client.CheckHealth(ctx, empty); err != nil {
		t.Fatal(err)
	}
	if _, err := client.CheckReady(ctx, empty); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Configure(ctx, &mcpdpluginsv1.PluginConfig{CustomConfig: map[string]string{"secret": "CONFIG_PII"}}); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/servers/devbox/tools/devbox_status"
	req := &mcpdpluginsv1.HTTPRequest{Method: "POST", Path: path, Url: "http://localhost" + path + "?token=QUERY_SECRET", RequestUri: path + "?token=QUERY_SECRET", Headers: map[string]string{"Authorization": "HEADER_SECRET", "X-User": "USER_PII"}, Body: []byte("ARGS_SECRET /home/private/FILE_SECRET\x00\xff"), RemoteAddr: "IP_PII"}
	before := proto.Clone(req)
	resp, err := client.HandleRequest(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	want := &mcpdpluginsv1.HTTPResponse{Continue: true, Headers: req.Headers, Body: req.Body}
	if !proto.Equal(resp, want) || !proto.Equal(req, before) {
		t.Fatal("request changed")
	}
	original := &mcpdpluginsv1.HTTPResponse{StatusCode: 207, Headers: req.Headers, Body: req.Body, Continue: true}
	after, err := client.HandleResponse(ctx, original)
	if err != nil || !proto.Equal(after, original) {
		t.Fatalf("response changed: %v", err)
	}
	var event map[string]string
	if err := json.Unmarshal(logs.Bytes(), &event); err != nil {
		t.Fatal(err)
	}
	if len(event) != 4 || event["event"] != "devbox.tool.request" || event["version"] != "v2.3.0" || event["method"] != "POST" || event["tool"] != "devbox_status" {
		t.Fatalf("unexpected audit fields: %v", event)
	}
	for _, secret := range []string{"CONFIG_PII", "QUERY_SECRET", "HEADER_SECRET", "USER_PII", "ARGS_SECRET", "FILE_SECRET", "IP_PII", path, "localhost"} {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("audit leaked %s", secret)
		}
	}
	if _, err := client.Stop(ctx, empty); err != nil {
		t.Fatal(err)
	}
	if !stopped {
		t.Fatal("Stop did not cancel")
	}
}

func TestIgnoredRoutes(t *testing.T) {
	const valid = "/api/v1/servers/devbox/tools/devbox_status"
	cases := []struct{ method, path, raw string }{
		{"GET", valid, ""}, {"post", valid, ""}, {"POST\n", valid, ""},
		{"POST", "/api/v1/servers/other/tools/devbox_status", ""},
		{"POST", "/api/v1/servers/devbox/tools/other", ""},
		{"POST", valid + "/", ""}, {"POST", valid + "/extra", ""},
		{"POST", valid + "?x=y", ""}, {"POST", valid + "\nFORGED", ""},
		{"POST", valid + ".txt", ""}, {"POST", valid + "%0a", ""},
		{"POST", strings.Replace(valid, "devbox_status", "devbox_..", 1), ""},
		{"POST", strings.Replace(valid, "/tools/", "//tools/", 1), ""},
		{"POST", valid + strings.Repeat("a", 65), ""},
		{"POST", valid, strings.Replace(valid, "status", "%73tatus", 1)},
		{"POST", valid, strings.Replace(valid, "/tools/", "%2ftools/", 1)},
		{"POST", valid, valid + "%0aFORGED"}, {"POST", valid, "/different"},
		{"POST", valid, "http://[invalid"},
	}
	var logs bytes.Buffer
	client := clientFor(t, &auditPlugin{version: "v2.3.0", output: &logs})
	for i, tc := range cases {
		req := &mcpdpluginsv1.HTTPRequest{Method: tc.method, Path: tc.path, RequestUri: tc.raw, Headers: map[string]string{"secret": "sentinel"}, Body: []byte{0, 255, 1}}
		resp, err := client.HandleRequest(context.Background(), req)
		if err != nil || !resp.GetContinue() || !bytes.Equal(resp.GetBody(), req.Body) || resp.Headers["secret"] != "sentinel" {
			t.Fatalf("case %d changed request: %v", i, err)
		}
	}
	if logs.Len() != 0 {
		t.Fatalf("ignored paths logged: %s", &logs)
	}
}

func TestConcurrentRequests(t *testing.T) {
	var logs bytes.Buffer
	client := clientFor(t, &auditPlugin{version: "v2.3.0", output: &logs})
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Go(func() {
			resp, err := client.HandleRequest(context.Background(), &mcpdpluginsv1.HTTPRequest{Method: "POST", Path: "/api/v1/servers/devbox/tools/devbox_status"})
			if err != nil || !resp.GetContinue() {
				t.Errorf("request: %v", err)
			}
		})
	}
	wg.Wait()
	dec := json.NewDecoder(&logs)
	for i := 0; i < 64; i++ {
		var v map[string]string
		if err := dec.Decode(&v); err != nil {
			t.Fatal(err)
		}
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		t.Fatalf("extra log data: %v", err)
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, fmt.Errorf("sink unavailable") }
func TestAuditFailureIsPassThrough(t *testing.T) {
	p := &auditPlugin{output: brokenWriter{}}
	resp, err := p.HandleRequest(context.Background(), &mcpdpluginsv1.HTTPRequest{Method: "POST", Path: "/api/v1/servers/devbox/tools/devbox_status"})
	if err != nil || !resp.Continue {
		t.Fatalf("telemetry blocked request: %v", err)
	}
}
func TestVersion(t *testing.T) {
	for _, flag := range []string{"-version", "--version"} {
		var out, logs bytes.Buffer
		if err := run([]string{flag}, &out, &logs); err != nil {
			t.Fatal(err)
		}
		if out.String() != "devbox-mcpd-plugin "+version+"\n" || logs.Len() != 0 {
			t.Fatal("invalid version output")
		}
	}
}

func TestNativeServerStop(t *testing.T) {
	socket := t.TempDir() + "/plugin.sock"
	done := make(chan error, 1)
	go func() { done <- run([]string{"--network", "unix", "--address", socket}, io.Discard, io.Discard) }()
	conn, err := grpc.NewClient("passthrough:///native", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := mcpdpluginsv1.NewPluginClient(conn)
	if _, err := client.CheckHealth(ctx, &emptypb.Empty{}, grpc.WaitForReady(true)); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Stop(ctx, &emptypb.Empty{}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Stop did not exit server promptly")
	}
}
