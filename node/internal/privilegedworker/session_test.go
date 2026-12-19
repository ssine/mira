package privilegedworker

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"
)

func TestStartServeRequest(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	served := make(chan error, 1)
	session, err := Start(ctx, Bootstrap{Roots: []string{"/"}}, func(_ context.Context, boot Bootstrap) error {
		go func() {
			served <- Serve(ctx, boot, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/process" {
					http.NotFound(w, r)
					return
				}
				body, _ := io.ReadAll(r.Body)
				_, _ = w.Write(body)
			}))
		}()
		return nil
	})
	if err != nil {
		select {
		case serveErr := <-served:
			t.Fatalf("%v (serve: %v)", err, serveErr)
		default:
			t.Fatal(err)
		}
	}
	defer session.Close()

	response, err := session.Request(ctx, "process", []byte(`{"action":"count"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != `{"action":"count"}` {
		t.Fatalf("unexpected response: %s", body)
	}
	if err := session.Ping(ctx); err != nil {
		t.Fatal(err)
	}
}
