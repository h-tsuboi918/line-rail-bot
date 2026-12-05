package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

type routeTestTransport func(*http.Request) (*http.Response, error)

func (f routeTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestReplyForTextReturnsRailTimes(t *testing.T) {
	for _, test := range []struct {
		name             string
		subDestination   string
		intermediateLine string
	}{
		{name: "unset"},
		{name: "intermediate stop", subDestination: "途中", intermediateLine: "途中 17:50着\n"},
		{name: "transfer stop", subDestination: "乗換", intermediateLine: "乗換 18:00着\n"},
		{name: "cancelled stop", subDestination: "運休"},
		{name: "destination only", subDestination: "到着"},
		{name: "outside the route", subDestination: "別経路"},
	} {
		t.Run(test.name, func(t *testing.T) {
			testRailTimes(t, test.subDestination, test.intermediateLine)
		})
	}
}

func testRailTimes(t *testing.T, subDestination, intermediateLine string) {
	t.Helper()
	location := time.FixedZone("JST", 9*60*60)
	bot := homeBot{
		destination:    "35.0,139.0",
		subDestination: subDestination,
		location:       location,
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
					{"mode":"REGIONAL_RAIL","startTime":"2026-12-05T08:34:00Z","endTime":"2026-12-05T09:00:00Z","from":{"name":"出発"},"to":{"name":"乗換"},
						"intermediateStops":[{"name":"途中 Intermediate","arrival":"2026-12-05T08:50:00Z"},{"name":"運休","arrival":"2026-12-05T08:55:00Z","cancelled":true}]},
					{"mode":"REGIONAL_RAIL","startTime":"2026-12-05T09:04:00Z","endTime":"2026-12-05T09:18:00Z","from":{"name":"乗換"},"to":{"name":"到着"}},
					{"mode":"WALK","endTime":"2026-12-05T09:21:00Z"}
				]}]}`
			default:
				t.Fatalf("unexpected endpoint: %s", req.URL.Path)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		})},
	}

	route, err := bot.replyForText(context.Background(), "出発 17:29", time.Date(2026, 12, 5, 12, 0, 0, 0, location))
	if err != nil {
		t.Fatal(err)
	}
	if want := "出発 17:34発\n" + intermediateLine + "到着 18:18着"; route.text != want {
		t.Fatalf("route.text = %q, want %q", route.text, want)
	}
	if route.fromStation != "出発" || route.toStation != "到着" {
		t.Fatalf("stations = (%q, %q), want (出発, 到着)", route.fromStation, route.toStation)
	}
	wantTime := time.Date(2026, 12, 5, 17, 34, 0, 0, location)
	if !route.departureTime.Equal(wantTime) {
		t.Fatalf("departureTime = %v, want %v", route.departureTime, wantTime)
	}
}

func TestJorudanSearchURL(t *testing.T) {
	location := time.FixedZone("JST", 9*60*60)
	rawURL := jorudanSearchURL("東京", "立川", time.Date(2026, 12, 5, 8, 5, 0, 0, location))
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Scheme != "https" || parsed.Host != "www.jorudan.co.jp" || parsed.Path != "/norikae/cgi/nori.cgi" {
		t.Fatalf("unexpected URL base: %s", rawURL)
	}
	q := parsed.Query()
	for k, want := range map[string]string{
		"eki1": "東京",
		"eki2": "立川",
		"Dym":  "202612",
		"Ddd":  "05",
		"Dhh":  "08",
		"Dmn1": "0",
		"Dmn2": "5",
		"Cway": "0",
		"S":    "検索",
	} {
		if got := q.Get(k); got != want {
			t.Errorf("query[%s] = %q, want %q", k, got, want)
		}
	}
}

func TestRouteCard(t *testing.T) {
	location := time.FixedZone("JST", 9*60*60)
	route := routeResult{
		text:          "東京 08:00発\n新宿 08:15着\n立川 08:45着",
		fromStation:   "東京",
		toStation:     "立川",
		departureTime: time.Date(2026, 12, 5, 8, 0, 0, 0, location),
	}
	raw, err := json.Marshal(routeCard(route))
	if err != nil {
		t.Fatal(err)
	}
	cardJSON := string(raw)
	for _, want := range []string{
		`"type":"flex"`, `"type":"carousel"`, `"type":"bubble"`,
		"乗換案内検索結果", "東京 08:00発", "新宿 08:15着", "立川 08:45着",
		"詳細情報", "https://www.jorudan.co.jp/norikae/cgi/nori.cgi?",
		"データ提供: Transitous", transitousSources,
	} {
		if !strings.Contains(cardJSON, want) {
			t.Errorf("card lacks %q: %s", want, cardJSON)
		}
	}
	if strings.Contains(cardJSON, `"type":"button"`) && strings.Contains(cardJSON, `"label":"データの出典","uri":"`+transitousSources+`"}}`) {
		// データの出典は本文の極小テキストリンクのみとし、フッターボタンには含めない
		if strings.Count(cardJSON, `"type":"button"`) != 1 {
			t.Errorf("expected exactly 1 button in card: %s", cardJSON)
		}
	}
}
