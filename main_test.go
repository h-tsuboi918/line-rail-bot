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
		subDestinations  string
		intermediateLine string
	}{
		{name: "unset"},
		{name: "intermediate stop", subDestinations: "途中", intermediateLine: "途中 17:50着\n"},
		{name: "transfer stop", subDestinations: "乗換", intermediateLine: "乗換 18:00着\n"},
		{name: "multiple sub destinations", subDestinations: "途中, 乗換, 別経路", intermediateLine: "途中 17:50着\n乗換 18:00着\n"},
		{name: "cancelled stop", subDestinations: "運休"},
		{name: "destination only", subDestinations: "到着"},
		{name: "outside the route", subDestinations: "別経路"},
	} {
		t.Run(test.name, func(t *testing.T) {
			testRailTimes(t, test.subDestinations, test.intermediateLine)
		})
	}
}

func testRailTimes(t *testing.T, subDestinations, intermediateLine string) {
	t.Helper()
	location := time.FixedZone("JST", 9*60*60)
	destGeocodeCalls := 0
	client := &http.Client{Transport: routeTestTransport(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("User-Agent") != transitousAgent {
			t.Fatal("missing Transitous User-Agent")
		}
		var body string
		switch req.URL.Path {
		case "/api/v1/geocode":
			switch req.URL.Query().Get("text") {
			case "出発":
				body = `[{"id":"bus-1","name":"出発","type":"STOP","modes":["BUS"]},{"id":"rail-from","name":"出発","type":"STOP","lat":35.1,"lon":139.1,"modes":["REGIONAL_RAIL"]}]`
			case "到着":
				destGeocodeCalls++
				body = `[{"id":"rail-to","name":"到着","type":"STOP","lat":35.0,"lon":139.0,"modes":["REGIONAL_RAIL"]}]`
			default:
				t.Fatalf("unexpected geocode query: %s", req.URL.Query().Get("text"))
			}
		case "/api/v5/plan":
			query := req.URL.Query()
			if query.Get("toPlace") != "rail-to" || query.Get("fromPlace") != "rail-from" || query.Get("time") != "2026-12-05T17:29:00+09:00" {
				t.Fatalf("incorrect route parameters: %s", req.URL.RawQuery)
			}
			body = `{"itineraries":[{"legs":[
				{"mode":"WALK","startTime":"2026-12-05T08:29:00Z"},
				{"mode":"REGIONAL_RAIL","startTime":"2026-12-05T08:34:00Z","endTime":"2026-12-05T09:00:00Z","from":{"name":"出発 Shuppatsu"},"to":{"name":"乗換 Norikae"},
					"intermediateStops":[{"name":"途中 Intermediate","arrival":"2026-12-05T08:50:00Z"},{"name":"運休 Unkyu","arrival":"2026-12-05T08:55:00Z","cancelled":true}]},
				{"mode":"REGIONAL_RAIL","startTime":"2026-12-05T09:04:00Z","endTime":"2026-12-05T09:18:00Z","from":{"name":"乗換 Norikae"},"to":{"name":"到着 Tōchaku"}},
				{"mode":"WALK","endTime":"2026-12-05T09:21:00Z"}
			]}]}`
		default:
			t.Fatalf("unexpected endpoint: %s", req.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}

	bot := &railBot{
		transitous:      newTransitousClient(client),
		destination:     "到着",
		subDestinations: parseSubDestinations(subDestinations),
		location:        location,
	}

	now := time.Date(2026, 12, 5, 12, 0, 0, 0, location)
	route, err := bot.replyForText(context.Background(), "出発 17:29", now)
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

	// 2回目の検索では到着駅の geocode 結果がキャッシュされること
	if _, err := bot.replyForText(context.Background(), "出発 17:29", now); err != nil {
		t.Fatal(err)
	}
	if destGeocodeCalls != 1 {
		t.Fatalf("destination geocode calls = %d, want 1", destGeocodeCalls)
	}
}

func TestReplyForTextPicksFastestStationCandidate(t *testing.T) {
	location := time.FixedZone("JST", 9*60*60)
	client := &http.Client{Transport: routeTestTransport(func(req *http.Request) (*http.Response, error) {
		var body string
		switch req.URL.Path {
		case "/api/v1/geocode":
			switch req.URL.Query().Get("text") {
			case "発駅":
				body = `[
					{"id":"stop-jr","name":"発駅","type":"STOP","lat":35.100000,"lon":139.100000,"modes":["HIGHSPEED_RAIL","REGIONAL_RAIL"]},
					{"id":"stop-sub","name":"発駅","type":"STOP","lat":35.102000,"lon":139.101000,"modes":["REGIONAL_RAIL","SUBWAY"]}
				]`
			case "着駅":
				body = `[{"id":"stop-dest","name":"着駅","type":"STOP","lat":35.000000,"lon":139.000000,"modes":["REGIONAL_RAIL"]}]`
			}
		case "/api/v5/plan":
			if req.URL.Query().Get("fromPlace") == "stop-jr" {
				// 遠回り路線（遅い・途中駅を通らない）
				body = `{"itineraries":[{"legs":[
					{"mode":"REGIONAL_RAIL","startTime":"2026-12-05T12:03:00Z","endTime":"2026-12-05T12:46:00Z","from":{"name":"発駅 Hatsueki"},"to":{"name":"着駅 Chakueki"}}
				]}]}`
			} else {
				// 地下鉄経由（速い・途中駅を通る）
				body = `{"itineraries":[{"legs":[
					{"mode":"SUBWAY","startTime":"2026-12-05T12:04:00Z","endTime":"2026-12-05T12:21:00Z","from":{"name":"発駅 Hatsueki"},"to":{"name":"乗換駅 Norikae"},
						"intermediateStops":[{"name":"途中駅 Tochu","arrival":"2026-12-05T12:15:00Z"}]},
					{"mode":"REGIONAL_RAIL","startTime":"2026-12-05T12:29:00Z","endTime":"2026-12-05T12:37:00Z","from":{"name":"乗換駅 Norikae"},"to":{"name":"着駅 Chakueki"}}
				]}]}`
			}
		default:
			t.Fatalf("unexpected endpoint: %s", req.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}

	bot := &railBot{
		transitous:      newTransitousClient(client),
		destination:     "着駅",
		subDestinations: parseSubDestinations("途中駅,別駅"),
		location:        location,
	}

	route, err := bot.replyForText(context.Background(), "発駅 21:00", time.Date(2026, 12, 5, 20, 0, 0, 0, location))
	if err != nil {
		t.Fatal(err)
	}
	want := "発駅 21:04発\n途中駅 21:15着\n着駅 21:37着"
	if route.text != want {
		t.Fatalf("route.text = %q, want %q", route.text, want)
	}
}

func TestIsBetterRoutePrefersLaterDepartureOnSameArrival(t *testing.T) {
	location := time.FixedZone("JST", 9*60*60)
	earlier := routeResult{
		departureTime: time.Date(2026, 12, 5, 22, 13, 0, 0, location),
		arrivalTime:   time.Date(2026, 12, 5, 22, 51, 0, 0, location),
	}
	shorter := routeResult{
		departureTime: time.Date(2026, 12, 5, 22, 16, 0, 0, location),
		arrivalTime:   time.Date(2026, 12, 5, 22, 51, 0, 0, location),
	}
	if !isBetterRoute(shorter, earlier) {
		t.Fatal("expected shorter (later departure, same arrival) route to win")
	}
	if isBetterRoute(earlier, shorter) {
		t.Fatal("expected longer (earlier departure, same arrival) route not to win")
	}
}

func TestBuildReplyMessage(t *testing.T) {
	location := time.FixedZone("JST", 9*60*60)
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, location)
	client := &http.Client{Transport: routeTestTransport(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`[]`))}, nil
	})}
	bot := &railBot{
		transitous:  newTransitousClient(client),
		destination: "到着",
		location:    location,
	}

	if msg, outcome := bot.buildReplyMessage(context.Background(), "メニュー", now); msg == nil || outcome != "help" {
		t.Fatalf("expected help message for メニュー, got msg=%#v outcome=%q", msg, outcome)
	}
	if msg, outcome := bot.buildReplyMessage(context.Background(), "うん", now); msg != nil || outcome != "ignored_unknown_station" {
		t.Fatalf("expected nil reply for unknown station, got msg=%#v outcome=%q", msg, outcome)
	}
	if msg, outcome := bot.buildReplyMessage(context.Background(), "", now); msg != nil || outcome != "ignored_invalid_input" {
		t.Fatalf("expected nil reply for empty message, got msg=%#v outcome=%q", msg, outcome)
	}
}

func TestNormalizeStationName(t *testing.T) {
	for _, tc := range []struct {
		in, want string
	}{
		{"東京 Tokyo", "東京"},
		{"大阪 Ōsaka", "大阪"},
		{"新大阪 Shin-Osaka", "新大阪"},
		{"みなとみらい Minato-Mirai", "みなとみらい"},
		{"JR難波 JR-Namba", "JR難波"},
		{"新宿", "新宿"},
	} {
		if got := normalizeStationName(tc.in); got != tc.want {
			t.Errorf("normalizeStationName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestJorudanSearchURL(t *testing.T) {
	location := time.FixedZone("JST", 9*60*60)
	rawURL := jorudanSearchURL("東京 Tokyo", "立川 Tachikawa", time.Date(2026, 12, 5, 8, 5, 0, 0, location))
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Scheme != "https" || parsed.Host != "www.jorudan.co.jp" || parsed.Path != "/norikae/cgi/nori.cgi" {
		t.Fatalf("unexpected URL base: %s", rawURL)
	}
	q := parsed.Query()
	for k, want := range map[string]string{
		"Sok":  "1",
		"eki1": "東京",
		"eki2": "立川",
		"Dym":  "202612",
		"Ddd":  "05",
		"Dhh":  "08",
		"Dmn1": "0",
		"Dmn2": "5",
		"Cway": "0",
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
		`"type":"template"`, `"type":"carousel"`,
		"乗換案内検索結果", "東京 08:00発", "新宿 08:15着", "立川 08:45着",
		"詳細情報", "https://www.jorudan.co.jp/norikae/cgi/nori.cgi?",
	} {
		if !strings.Contains(cardJSON, want) {
			t.Errorf("card lacks %q: %s", want, cardJSON)
		}
	}
}
