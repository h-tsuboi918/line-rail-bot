package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/line/line-bot-sdk-go/v8/linebot/messaging_api"
	"github.com/line/line-bot-sdk-go/v8/linebot/webhook"
)

const (
	maxHTTPBodySize = 1 << 20
	defaultPort     = "8080"
)

// railBot は LINE Webhook の受信と経路検索の調停を行う。
type railBot struct {
	channelSecret   string
	lineAPI         *messaging_api.MessagingApiAPI
	transitous      *transitousClient
	destination     string
	subDestinations []string
	location        *time.Location

	destMu      sync.RWMutex
	destPlaces  []string
}

// initLogger は Cloud Logging 互換の JSON 構造化ロガーを初期化する。
func initLogger() {
	handler := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			switch a.Key {
			case slog.LevelKey:
				a.Key = "severity"
				if lvl, ok := a.Value.Any().(slog.Level); ok {
					switch {
					case lvl >= slog.LevelError:
						a.Value = slog.StringValue("ERROR")
					case lvl >= slog.LevelWarn:
						a.Value = slog.StringValue("WARNING")
					case lvl >= slog.LevelInfo:
						a.Value = slog.StringValue("INFO")
					default:
						a.Value = slog.StringValue("DEBUG")
					}
				}
			case slog.MessageKey:
				a.Key = "message"
			}
			return a
		},
	})
	slog.SetDefault(slog.New(handler))
}

func main() {
	initLogger()

	location := time.FixedZone("JST", 9*60*60)
	httpClient := &http.Client{Timeout: 8 * time.Second}

	lineAPI, err := messaging_api.NewMessagingApiAPI(
		requiredEnv("LINE_CHANNEL_ACCESS_TOKEN"),
		messaging_api.WithHTTPClient(httpClient),
	)
	if err != nil {
		slog.Error("failed to create LINE client", "error", err)
		os.Exit(1)
	}

	bot := &railBot{
		channelSecret:   requiredEnv("LINE_CHANNEL_SECRET"),
		lineAPI:         lineAPI,
		transitous:      newTransitousClient(httpClient),
		destination:     strings.TrimSpace(requiredEnv("ROUTE_DESTINATION")),
		subDestinations: parseSubDestinations(os.Getenv("SUB_DESTINATIONS")),
		location:        location,
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = defaultPort
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/line-rail-bot", bot.handleWebhook)
	mux.HandleFunc("/homebot", bot.handleWebhook)

	server := &http.Server{
		Addr:              ":" + port,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	slog.Info("server listening", "port", port)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("HTTP server stopped", "error", err)
		os.Exit(1)
	}
}

func requiredEnv(name string) string {
	value := os.Getenv(name)
	if value == "" {
		slog.Error("required environment variable is empty", "env", name)
		os.Exit(1)
	}
	return value
}

func (bot *railBot) handleWebhook(writer http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	req.Body = http.MaxBytesReader(writer, req.Body, maxHTTPBodySize)
	callback, err := webhook.ParseRequest(bot.channelSecret, req)
	if err != nil {
		slog.Warn("invalid LINE webhook request")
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

		start := time.Now()
		message, outcome := bot.buildReplyMessage(req.Context(), textMessage.Text, start.In(bot.location))
		slog.Info("processed text event",
			"outcome", outcome,
			"duration_ms", time.Since(start).Milliseconds(),
		)
		if message == nil {
			continue
		}

		if _, err := bot.lineAPI.ReplyMessage(&messaging_api.ReplyMessageRequest{
			ReplyToken: messageEvent.ReplyToken,
			Messages:   []messaging_api.MessageInterface{message},
		}); err != nil {
			slog.Error("LINE reply failed", "error_type", fmt.Sprintf("%T", err))
		}
	}

	writer.WriteHeader(http.StatusOK)
}

func (bot *railBot) buildReplyMessage(ctx context.Context, text string, now time.Time) (messaging_api.MessageInterface, string) {
	route, err := bot.replyForText(ctx, text, now)
	switch {
	case err == nil:
		return routeCard(route), "route_found"
	case errors.Is(err, errHelpRequested):
		return messaging_api.TextMessage{Text: "駅名と任意の時刻を送ってください。例: 横浜 17:29"}, "help"
	case errors.Is(err, errInvalidRouteInput):
		return nil, "ignored_invalid_input"
	case errors.Is(err, errUnknownStation):
		return nil, "ignored_unknown_station"
	case errors.Is(err, errNoRoute):
		return messaging_api.TextMessage{Text: "指定した時刻以降の鉄道経路が見つかりませんでした。"}, "no_route"
	default:
		slog.Error("route search failed", "error", err)
		return messaging_api.TextMessage{Text: "経路検索に失敗しました。時間をおいて再度お試しください。"}, "error"
	}
}
