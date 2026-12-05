package main

import (
	"context"
	"errors"
	"log"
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

	destMu     sync.RWMutex
	destCoords []string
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
	// 旧パスで登録された Webhook からのイベントも引き続き受け付ける。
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

func (bot *railBot) handleWebhook(writer http.ResponseWriter, req *http.Request) {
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

		message := bot.buildReplyMessage(req.Context(), textMessage.Text, time.Now().In(bot.location))
		if message == nil {
			continue
		}

		if _, err := bot.lineAPI.ReplyMessage(&messaging_api.ReplyMessageRequest{
			ReplyToken: messageEvent.ReplyToken,
			Messages:   []messaging_api.MessageInterface{message},
		}); err != nil {
			log.Printf("LINE reply failed: %T", err)
		}
	}

	writer.WriteHeader(http.StatusOK)
}

func (bot *railBot) buildReplyMessage(ctx context.Context, text string, now time.Time) messaging_api.MessageInterface {
	route, err := bot.replyForText(ctx, text, now)
	switch {
	case err == nil:
		return routeCard(route)
	case errors.Is(err, errHelpRequested):
		return messaging_api.TextMessage{Text: "駅名と任意の時刻を送ってください。例: 横浜 17:29"}
	case errors.Is(err, errInvalidRouteInput), errors.Is(err, errUnknownStation):
		// 通常の会話など駅名以外のメッセージには応答しない。
		return nil
	case errors.Is(err, errNoRoute):
		return messaging_api.TextMessage{Text: "指定した時刻以降の鉄道経路が見つかりませんでした。"}
	default:
		log.Printf("route search failed: %v", err)
		return messaging_api.TextMessage{Text: "経路検索に失敗しました。時間をおいて再度お試しください。"}
	}
}
