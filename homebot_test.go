package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type routeTestTransport func(*http.Request) (*http.Response, error)

func (f routeTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestReplyForTextReturnsRailTimes(t *testing.T) {
	location := time.FixedZone("JST", 9*60*60)
	bot := homeBot{
		destination: "35.0,139.0",
		location:    location,
		httpClient: &http.Client{Transport: routeTestTransport(func(req *http.Request) (*http.Response, error) {
			if req.Header.Get("User-Agent") != transitousAgent {
				t.Fatal("missing Transitous User-Agent")
			}
			var body string
			switch req.URL.Path {
			case "/api/v1/geocode":
				body = `[{"name":"出発","type":"STOP","modes":["BUS"]},{"name":"出発","type":"STOP","lat":35.1,"lon":139.1,"modes":["REGIONAL_RAIL"]}]`
			case "/api/v5/plan":
				query := req.URL.Query()
				if query.Get("toPlace") != "35.0,139.0" || query.Get("fromPlace") != "35.100000,139.100000" || query.Get("time") != "2026-12-05T17:29:00+09:00" {
					t.Fatal("incorrect route parameters")
				}
				body = `{"itineraries":[{"legs":[
					{"mode":"WALK","startTime":"2026-12-05T08:29:00Z"},
					{"mode":"REGIONAL_RAIL","startTime":"2026-12-05T08:34:00Z","endTime":"2026-12-05T09:18:00Z","from":{"name":"出発"},"to":{"name":"到着"}},
					{"mode":"WALK","endTime":"2026-12-05T09:21:00Z"}
				]}]}`
			default:
				t.Fatalf("unexpected endpoint: %s", req.URL.Path)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		})},
	}

	reply, err := bot.replyForText(context.Background(), "出発 17:29", time.Date(2026, 12, 5, 12, 0, 0, 0, location))
	if err != nil {
		t.Fatal(err)
	}
	if want := "出発 17:34発\n到着 18:18着\nデータ提供: Transitous " + transitousSources; reply != want {
		t.Fatalf("reply = %q, want %q", reply, want)
	}
}
