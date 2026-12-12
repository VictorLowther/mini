package model

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestImageInputOfFieldSpellings(t *testing.T) {
	cases := []struct {
		name  string
		entry map[string]any
		want  bool
	}{
		{"sushi modalities", map[string]any{"input_modalities": []any{"text", "image"}}, true},
		{"sushi capability", map[string]any{"capabilities": []any{"chat", "vision"}}, true},
		{"llama nested", map[string]any{
			"meta": map[string]any{
				"architecture": map[string]any{
					"input_modalities": []any{"text", "image"},
				},
			},
		}, true},
		{"omlx model type", map[string]any{"model_type": "vlm"}, true},
		{"text only", map[string]any{"input_modalities": []any{"text"}, "capabilities": []any{"chat"}}, false},
		{"silent", map[string]any{"id": "m"}, false},
	}
	for _, tc := range cases {
		if got := imageInputOf(tc.entry); got != tc.want {
			t.Errorf("%s: imageInputOf = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestDiscoverImageInputConfigWinsBothWays(t *testing.T) {
	resetWindowCache()
	t.Cleanup(resetWindowCache)
	for _, tc := range []struct {
		modalities []string
		want       bool
	}{
		{[]string{"text", "image"}, true},
		{[]string{"text"}, false},
	} {
		s := &Sushi{Model: "m", InputModalities: tc.modalities}
		got, from := s.DiscoverImageInput(context.Background())
		if got != tc.want || from != InputFromConfig {
			t.Errorf("%v: got (%v, %q), want (%v, config)", tc.modalities, got, from, tc.want)
		}
	}
}

func TestDiscoverImageInputFromServerUsesTheCachedList(t *testing.T) {
	resetWindowCache()
	t.Cleanup(resetWindowCache)
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		fmt.Fprint(w, `{"object":"list","data":[{"id":"vlm-1","loaded":true,"capabilities":["chat","vision"],"input_modalities":["text","image"]}]}`)
	}))
	defer srv.Close()
	s := &Sushi{BaseURL: srv.URL, Model: "vlm-1"}
	got, from := s.DiscoverImageInput(context.Background())
	if !got || from != InputFromServer {
		t.Fatalf("got (%v, %q), want (true, server)", got, from)
	}
	if calls != 1 {
		t.Fatalf("server asked %d times, want 1", calls)
	}
	// The context window lookup rides the same answer; it must not ask again.
	if _, err := s.cachedServerContextWindow(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("second startup fact asked the server %d times, want 0 more", calls)
	}
}
