package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/line/line-bot-sdk-go/v8/linebot/messaging_api"
	"github.com/line/line-bot-sdk-go/v8/linebot/webhook"
)

const (
	transitousAPI     = "https://api.transitous.org/api"
	transitousAgent   = "line-rail-bot/1.0 (+https://github.com/h-tsuboi918/line-rail-bot)"
	jorudanSearchBase = "https://www.jorudan.co.jp/norikae/cgi/nori.cgi"
	maxHTTPBodySize   = 1 << 20
	maxStationLength  = 100
	maxStationCand    = 3
)

var (
	departureTimePattern = regexp.MustCompile(`^(.+?)[[:space:]　]*([01][0-9]|2[0-3]):?([0-5][0-9])$`)
	invalidTimeSuffix    = regexp.MustCompile(`[[:space:]　]*[0-9]{1,2}:?[0-9]{2}$`)
	latLonPattern        = regexp.MustCompile(`^-?[0-9]+(?:\.[0-9]+)?,-?[0-9]+(?:\.[0-9]+)?$`)
	errHelpRequested     = errors.New("help requested")
	errInvalidRouteInput = errors.New("invalid route input")
	errUnknownStation    = errors.New("unknown station")
	errNoRoute           = errors.New("no rail route")
)

type homeBot struct {
	channelSecret   string
	lineAPI         *messaging_api.MessagingApiAPI
	destination     string
	subDestinations []string
	httpClient      *http.Client
	location        *time.Location
}

type stationResult struct {
	Name  string   `json:"name"`
	Type  string   `json:"type"`
	Lat   float64  `json:"lat"`
	Lon   float64  `json:"lon"`
	Modes []string `json:"modes"`
}

type transitLeg struct {
	Mode      string    `json:"mode"`
	StartTime time.Time `json:"startTime"`
	EndTime   time.Time `json:"endTime"`
	From      struct {
		Name string `json:"name"`
	} `json:"from"`
	To                transitStop   `json:"to"`
	IntermediateStops []transitStop `json:"intermediateStops"`
}

type transitStop struct {
	Name      string    `json:"name"`
	Arrival   time.Time `json:"arrival"`
	Cancelled bool      `json:"cancelled"`
}

// routeResult は経路検索の結果テキストと乗換案内リンク生成に必要な情報を保持する。
type routeResult struct {
	text          string
	fromStation   string
	toStation     string
	departureTime time.Time
	arrivalTime   time.Time
}

func main() {
	location := time.FixedZone("JST", 9*60*60)
	httpClient := &http.Client{Timeout: 8 * time.Second}

	lineAPI, err := messaging_api.NewMessagingApiAPI(
		requiredEnv("LINE_CHANNEL_ACCESS_TOKEN"),
		messaging_api.WithHTTPClient(httpClient),
	)
	if err != nil {
		log.Fatal("create LINE client: ", err)
	}

	subDestRaw := os.Getenv("SUB_DESTINATIONS")
	if strings.TrimSpace(subDestRaw) == "" {
		// 旧環境変数 SUB_DESTINATION からの移行期間中の後方互換
		subDestRaw = os.Getenv("SUB_DESTINATION")
	}

	bot := &homeBot{
		channelSecret:   requiredEnv("LINE_CHANNEL_SECRET"),
		lineAPI:         lineAPI,
		destination:     strings.TrimSpace(requiredEnv("ROUTE_DESTINATION")),
		subDestinations: parseSubDestinations(subDestRaw),
		httpClient:      httpClient,
		location:        location,
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/line-rail-bot", bot.handleWebhook)
	// Keep receiving LINE events while the registered webhook URL is updated.
	mux.HandleFunc("/homebot", bot.handleWebhook)

	server := &http.Server{
		Addr:              ":" + port,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Printf("listening on :%s", port)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal("HTTP server: ", err)
	}
}

func requiredEnv(name string) string {
	value := os.Getenv(name)
	if value == "" {
		log.Fatalf("required environment variable is empty: %s", name)
	}
	return value
}

func (bot *homeBot) handleWebhook(writer http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	req.Body = http.MaxBytesReader(writer, req.Body, maxHTTPBodySize)
	callback, err := webhook.ParseRequest(bot.channelSecret, req)
	if err != nil {
		log.Print("invalid LINE webhook request")
		http.Error(writer, "invalid webhook request", http.StatusBadRequest)
		return
	}

	for _, event := range callback.Events {
		messageEvent, ok := event.(webhook.MessageEvent)
		if !ok {
			continue
		}
		textMessage, ok := messageEvent.Message.(webhook.TextMessageContent)
		if !ok {
			continue
		}

		route, err := bot.replyForText(req.Context(), textMessage.Text, time.Now().In(bot.location))
		var reply string
		var message messaging_api.MessageInterface
		switch {
		case err == nil:
			message = routeCard(route)
		case errors.Is(err, errHelpRequested):
			reply = "駅名と任意の時刻を送ってください。例: 横浜 17:29"
		case errors.Is(err, errInvalidRouteInput), errors.Is(err, errUnknownStation):
			// 通常の会話など駅名以外のメッセージには応答しない
			continue
		case errors.Is(err, errNoRoute):
			reply = "指定した時刻以降の鉄道経路が見つかりませんでした。"
		default:
			log.Printf("route search failed: %v", err)
			reply = "経路検索に失敗しました。時間をおいて再度お試しください。"
		}
		if message == nil {
			message = messaging_api.TextMessage{Text: reply}
		}

		if _, err := bot.lineAPI.ReplyMessage(&messaging_api.ReplyMessageRequest{
			ReplyToken: messageEvent.ReplyToken,
			Messages: []messaging_api.MessageInterface{
				message,
			},
		}); err != nil {
			log.Printf("LINE reply failed: %T", err)
		}
	}

	writer.WriteHeader(http.StatusOK)
}

// jorudanSearchURL は出発駅・到着駅・出発日時からジョルダン乗換案内の検索URLを生成する。
func jorudanSearchURL(from, to string, departureTime time.Time) string {
	params := url.Values{
		"Sok":  {"1"},
		"eki1": {normalizeStationName(from)},
		"eki2": {normalizeStationName(to)},
		"Dym":  {departureTime.Format("200601")},
		"Ddd":  {departureTime.Format("02")},
		"Dhh":  {departureTime.Format("15")},
		"Dmn1": {strconv.Itoa(departureTime.Minute() / 10)},
		"Dmn2": {strconv.Itoa(departureTime.Minute() % 10)},
		"Cway": {"0"},
	}
	return jorudanSearchBase + "?" + params.Encode()
}

// routeCard は旧版と同じ CarouselTemplate 形式で経路検索結果を返す。
func routeCard(route routeResult) *messaging_api.TemplateMessage {
	const title = "乗換案内検索結果"
	detailURL := jorudanSearchURL(route.fromStation, route.toStation, route.departureTime)

	return &messaging_api.TemplateMessage{
		AltText: title,
		Template: &messaging_api.CarouselTemplate{
			Columns: []messaging_api.CarouselColumn{
				{
					Title: title,
					Text:  route.text,
					Actions: []messaging_api.ActionInterface{
						&messaging_api.UriAction{
							Label: "詳細情報",
							Uri:   detailURL,
						},
					},
				},
			},
		},
	}
}

// parseSubDestinations はカンマまたは読点区切りの途中駅名一覧を正規化して返す。
func parseSubDestinations(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '、'
	})
	seen := make(map[string]struct{}, len(parts))
	result := make([]string, 0, len(parts))
	for _, p := range parts {
		name := normalizeStationName(p)
		if name == "" {
			continue
		}
		key := strings.TrimSuffix(name, "駅")
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, name)
	}
	return result
}

func (bot *homeBot) replyForText(ctx context.Context, text string, now time.Time) (routeResult, error) {
	origin, departureTime, err := parseRouteInput(text, now, bot.location)
	if err != nil {
		return routeResult{}, err
	}

	origins, err := bot.findStations(ctx, origin)
	if err != nil {
		return routeResult{}, err
	}

	destinations, err := bot.resolveDestination(ctx)
	if err != nil {
		return routeResult{}, err
	}

	var best routeResult
	var lastErr error
	for _, fromCoord := range origins {
		for _, toCoord := range destinations {
			candidate, err := bot.searchRoute(ctx, fromCoord, toCoord, departureTime)
			if err != nil {
				lastErr = err
				continue
			}
			if isBetterRoute(candidate, best) {
				best = candidate
			}
		}
	}
	if !best.arrivalTime.IsZero() {
		return best, nil
	}
	if lastErr != nil {
		return routeResult{}, lastErr
	}
	return routeResult{}, errNoRoute
}

// isBetterRoute は到着時刻が早い経路を優先し、同着の場合は出発時刻が遅い（所要時間が短い）経路を優先する。
func isBetterRoute(candidate, current routeResult) bool {
	if current.arrivalTime.IsZero() {
		return true
	}
	if candidate.arrivalTime.Before(current.arrivalTime) {
		return true
	}
	return candidate.arrivalTime.Equal(current.arrivalTime) && candidate.departureTime.After(current.departureTime)
}

// resolveDestination は ROUTE_DESTINATION が緯度経度ならそのまま返し、駅名なら座標へ解決する。
func (bot *homeBot) resolveDestination(ctx context.Context) ([]string, error) {
	dest := strings.TrimSpace(bot.destination)
	if latLonPattern.MatchString(dest) {
		return []string{dest}, nil
	}
	return bot.findStations(ctx, dest)
}

func parseRouteInput(text string, now time.Time, location *time.Location) (string, time.Time, error) {
	text = strings.TrimSpace(text)
	if isHelpCommand(text) {
		return "", time.Time{}, errHelpRequested
	}
	if text == "" || utf8.RuneCountInString(text) > maxStationLength || strings.Contains(text, "運行情報") {
		return "", time.Time{}, errInvalidRouteInput
	}
	now = now.In(location)

	if match := departureTimePattern.FindStringSubmatch(text); match != nil {
		origin := strings.TrimSpace(match[1])
		if origin == "" {
			return "", time.Time{}, errInvalidRouteInput
		}
		hour, err := strconv.Atoi(match[2])
		if err != nil {
			return "", time.Time{}, fmt.Errorf("parse matched departure hour: %w", err)
		}
		minute, err := strconv.Atoi(match[3])
		if err != nil {
			return "", time.Time{}, fmt.Errorf("parse matched departure minute: %w", err)
		}
		departureTime := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, location)
		if now.Hour() <= 1 && hour >= 22 {
			departureTime = departureTime.AddDate(0, 0, -1)
		}
		return origin, departureTime, nil
	}
	if invalidTimeSuffix.MatchString(text) {
		return "", time.Time{}, errInvalidRouteInput
	}

	return text, now, nil
}

func isHelpCommand(text string) bool {
	switch text {
	case "Bot", "ボット", "ぼっと", "Menu", "メニュー", "めにゅー":
		return true
	default:
		return false
	}
}

// findStations は同名かつ鉄道モードを持つ駅候補の座標を最大 maxStationCand 件まで返す。
func (bot *homeBot) findStations(ctx context.Context, name string) ([]string, error) {
	var results []stationResult
	params := url.Values{"text": {name}, "language": {"ja"}, "type": {"STOP"}}
	if err := bot.getTransitous(ctx, "/v1/geocode", params, &results); err != nil {
		return nil, err
	}

	target := strings.TrimSuffix(normalizeStationName(name), "駅")
	seen := make(map[string]struct{}, maxStationCand)
	stations := make([]string, 0, maxStationCand)
	for _, result := range results {
		if result.Type != "STOP" || strings.TrimSuffix(normalizeStationName(result.Name), "駅") != target {
			continue
		}
		hasRail := false
		for _, mode := range result.Modes {
			if isRailMode(mode) {
				hasRail = true
				break
			}
		}
		if !hasRail {
			continue
		}
		coord := fmt.Sprintf("%f,%f", result.Lat, result.Lon)
		if _, exists := seen[coord]; exists {
			continue
		}
		seen[coord] = struct{}{}
		stations = append(stations, coord)
		if len(stations) >= maxStationCand {
			break
		}
	}
	if len(stations) == 0 {
		return nil, errUnknownStation
	}
	return stations, nil
}

// normalizeStationName は「日本語駅名 ローマ字」表記から末尾のアルファベット表記を除去する。
func normalizeStationName(name string) string {
	name = strings.TrimSpace(name)
	idx := strings.IndexByte(name, ' ')
	if idx <= 0 {
		return name
	}
	prefix := strings.TrimSpace(name[:idx])
	suffix := strings.TrimSpace(name[idx+1:])
	if prefix == "" || suffix == "" {
		return name
	}
	hasNonASCII := false
	for _, r := range prefix {
		if r > unicode.MaxASCII {
			hasNonASCII = true
			break
		}
	}
	if !hasNonASCII {
		return name
	}
	for _, r := range suffix {
		if !unicode.Is(unicode.Latin, r) && !unicode.IsDigit(r) && !unicode.IsSpace(r) && !strings.ContainsRune("-'’./()", r) {
			return name
		}
	}
	return prefix
}

func isRailMode(mode string) bool {
	switch mode {
	case "RAIL", "REGIONAL_RAIL", "HIGH_SPEED_RAIL", "LONG_DISTANCE", "NIGHT_RAIL", "SUBWAY", "SUBURBAN", "METRO", "TRAM", "MONORAIL":
		return true
	default:
		return false
	}
}

func (bot *homeBot) searchRoute(ctx context.Context, origin, destination string, departureTime time.Time) (routeResult, error) {
	params := url.Values{
		"fromPlace":      {origin},
		"toPlace":        {destination},
		"time":           {departureTime.Format(time.RFC3339)},
		"transitModes":   {"RAIL,SUBWAY,SUBURBAN"},
		"numItineraries": {"1"},
	}
	var result struct {
		Itineraries []struct {
			Legs []transitLeg `json:"legs"`
		} `json:"itineraries"`
	}
	if err := bot.getTransitous(ctx, "/v5/plan", params, &result); err != nil {
		return routeResult{}, err
	}
	type subStopHit struct {
		name    string
		arrival time.Time
	}
	for _, itinerary := range result.Itineraries {
		var first, last *transitLeg
		var subHits []subStopHit
		recorded := make(map[string]struct{}, len(bot.subDestinations))
		recordSub := func(stop transitStop, fallbackArrival time.Time) {
			if len(bot.subDestinations) == 0 {
				return
			}
			matched, ok := bot.matchSubDestination(stop)
			if !ok {
				return
			}
			key := strings.TrimSuffix(matched, "駅")
			if _, exists := recorded[key]; exists {
				return
			}
			arrival := stop.Arrival
			if arrival.IsZero() {
				arrival = fallbackArrival
			}
			if arrival.IsZero() {
				return
			}
			recorded[key] = struct{}{}
			subHits = append(subHits, subStopHit{name: matched, arrival: arrival})
		}

		for i := range itinerary.Legs {
			leg := &itinerary.Legs[i]
			if !isRailMode(leg.Mode) {
				continue
			}
			if first == nil {
				first = leg
			}
			last = leg
			for _, stop := range leg.IntermediateStops {
				recordSub(stop, time.Time{})
			}
			recordSub(leg.To, leg.EndTime)
		}
		if first != nil && !first.StartTime.IsZero() && !last.EndTime.IsZero() {
			startLocal := first.StartTime.In(bot.location)
			endLocal := last.EndTime.In(bot.location)
			fromName := normalizeStationName(first.From.Name)
			toName := normalizeStationName(last.To.Name)
			reply := fmt.Sprintf("%s %s発\n", fromName, startLocal.Format("15:04"))
			for _, hit := range subHits {
				if hit.arrival.After(first.StartTime) && hit.arrival.Before(last.EndTime) {
					reply += fmt.Sprintf("%s %s着\n", hit.name, hit.arrival.In(bot.location).Format("15:04"))
				}
			}
			reply += fmt.Sprintf("%s %s着", toName, endLocal.Format("15:04"))
			return routeResult{
				text:          reply,
				fromStation:   fromName,
				toStation:     toName,
				departureTime: startLocal,
				arrivalTime:   endLocal,
			}, nil
		}
	}
	return routeResult{}, errNoRoute
}

func (bot *homeBot) matchSubDestination(stop transitStop) (string, bool) {
	if stop.Cancelled {
		return "", false
	}
	stopName := strings.TrimSuffix(normalizeStationName(stop.Name), "駅")
	for _, sub := range bot.subDestinations {
		if strings.TrimSuffix(sub, "駅") == stopName {
			return sub, true
		}
	}
	return "", false
}

func (bot *homeBot) getTransitous(ctx context.Context, path string, query url.Values, result any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, transitousAPI+path+"?"+query.Encode(), nil)
	if err != nil {
		return fmt.Errorf("build Transitous %s request", path)
	}
	req.Header.Set("User-Agent", transitousAgent)
	response, err := bot.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("Transitous %s request failed (%T)", path, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("Transitous %s returned HTTP %d", path, response.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 4*maxHTTPBodySize)).Decode(result); err != nil {
		return fmt.Errorf("decode Transitous %s response (%T)", path, err)
	}
	return nil
}
