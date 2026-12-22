package transport

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/shoemoney/devbox/pkg/proto"
)

func TestControlResponsesAreBounded(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusBadRequest} {
		f := &fakeTransport{status: status, errAfter: 1 << 27} // gives up long after any cap
		_, err := clientWith(f).Head("s")
		if err == nil {
			t.Fatal("endless response accepted")
		}
		limit := int64(16<<20 + 1)
		if status != http.StatusOK {
			limit = maxErrorBody
		}
		if got := f.bodies[0].read; got > limit {
			t.Fatalf("status %d: read %d bytes, cap %d", status, got, limit)
		}
	}
}

func TestUploadErrorResponseIsBounded(t *testing.T) {
	f := &fakeTransport{status: http.StatusBadRequest, errAfter: 1 << 27}
	if err := clientWith(f).PutBlob("h", []byte("x")); err == nil {
		t.Fatal("error accepted")
	}
	if got := f.bodies[0].read; got > maxErrorBody {
		t.Fatalf("read %d bytes", got)
	}
}

func TestStatusErrorIsTyped(t *testing.T) {
	err := clientWith(&fakeTransport{status: http.StatusNotFound}).ReportHealth(context.Background(), proto.HealthReport{})
	var se interface{ HTTPStatus() int }
	if !errors.As(err, &se) || se.HTTPStatus() != http.StatusNotFound {
		t.Fatalf("%T %v", err, err)
	}
}

func TestEventStreamErrorBodyIsBounded(t *testing.T) {
	f := &fakeTransport{status: http.StatusBadGateway, errAfter: 1 << 27}
	if err := clientWith(f).Events(context.Background(), "s", func(proto.Event) {}); err == nil {
		t.Fatal("error accepted")
	}
	if got := f.bodies[0].read; got > maxErrorBody {
		t.Fatalf("read %d bytes, cap %d", got, maxErrorBody)
	}
}
