package sdbimport

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAuthenticateAPIKeySendsHeaderAndVerifiesIdentity(t *testing.T) {
	const testKey = "test-api-key-not-a-real-secret"
	var sawHeader bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("ApiKey"); got != testKey {
			t.Errorf("ApiKey header = %q, want the configured value", got)
		} else {
			sawHeader = true
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"me":{"name":"RelicBeckwelf"}}}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	name, err := c.AuthenticateAPIKey(context.Background(), testKey)
	if err != nil {
		t.Fatalf("AuthenticateAPIKey: %v", err)
	}
	if !sawHeader {
		t.Fatal("the request never carried the ApiKey header")
	}
	if name != "RelicBeckwelf" {
		t.Fatalf("name = %q, want RelicBeckwelf", name)
	}
}

func TestAuthenticateAPIKeyRefusesAnUnauthorizedAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errors":[{"message":"not authorized"}]}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	if _, err := c.AuthenticateAPIKey(context.Background(), "bad-key"); err == nil {
		t.Fatal("an unauthorized answer was accepted as a valid key")
	}
}

func TestAPIKeyIsUsedOnLaterQueries(t *testing.T) {
	const testKey = "test-api-key-not-a-real-secret"
	queries := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("ApiKey") != testKey {
			t.Errorf("query %d lost the ApiKey header", queries)
		}
		var payload struct {
			Query string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		queries++
		if strings.Contains(payload.Query, "me { name }") {
			_, _ = w.Write([]byte(`{"data":{"me":{"name":"RelicBeckwelf"}}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"queryTags":{"count":0,"tags":[]}}}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	if _, err := c.AuthenticateAPIKey(context.Background(), testKey); err != nil {
		t.Fatalf("AuthenticateAPIKey: %v", err)
	}
	var out struct {
		QueryTags struct {
			Count int `json:"count"`
		} `json:"queryTags"`
	}
	if err := c.Query(context.Background(), `{ queryTags(input:{per_page:1}) { count } }`, nil, &out); err != nil {
		t.Fatalf("Query: %v", err)
	}
	if queries < 2 {
		t.Fatalf("only %d requests were made", queries)
	}
}
