package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/rollbar/rollbar-go"
)

// setupErrorReporting points the Rollbar SDK at Flightdeck. The variables are
// absent locally and in CI, which is normal: then nothing is reported.
func setupErrorReporting() {
	token, endpoint := os.Getenv("ROLLBAR_ACCESS_TOKEN"), os.Getenv("ROLLBAR_ENDPOINT")
	// The Terraform module sets ROLLBAR_ENDPOINT on the function, but the token
	// only arrives through `secrets exec`, the image's entry point. An endpoint
	// with no token means it didn't run, or found no token, so say so loudly.
	if endpoint != "" && token == "" {
		slog.Error("ROLLBAR_ENDPOINT is set but ROLLBAR_ACCESS_TOKEN is not; " +
			"the function may be running without its secrets")
	}
	if token == "" || endpoint == "" {
		rollbar.SetEnabled(false)
		return
	}
	rollbar.SetToken(token)
	rollbar.SetEndpoint(endpoint)
	rollbar.SetEnvironment(os.Getenv("ENVIRONMENT"))
	rollbar.SetCodeVersion(os.Getenv("GIT_SHA"))
	// The SDK's default HTTP client never times out.
	rollbar.SetHTTPClient(&http.Client{Timeout: 3 * time.Second})
}

// reportErrors wraps a handler. It runs the handler, reports the error it
// returns or a panic, and sends what is queued before the call ends. Lambda
// freezes the function the moment the handler returns, so a report still in
// the queue would not be sent.
func reportErrors(handle func(context.Context, events.SNSEvent) error) func(context.Context, events.SNSEvent) error {
	return func(ctx context.Context, event events.SNSEvent) (err error) {
		defer func() {
			p := recover()
			switch {
			case p != nil:
				rollbar.LogPanic(p, false)
			case err != nil:
				rollbar.ErrorWithExtras(rollbar.ERR, err, reportContext(event))
			}
			flushErrors(3 * time.Second)
			if p != nil {
				panic(p)
			}
		}()
		return handle(ctx, event)
	}
}

// flushErrors waits for queued reports to send, but never longer than limit.
// The SDK's own Wait has no time limit, and it retries a send that times out.
func flushErrors(limit time.Duration) {
	done := make(chan struct{})
	go func() {
		rollbar.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(limit):
	}
}

// reportContext is the custom data sent with an error report: identifiers
// only. The SES notification holds the sender, every recipient, the subject
// and the headers, so it is never sent. It runs while an error is being
// reported, so it must cope with any event.
func reportContext(event events.SNSEvent) map[string]any {
	extras := map[string]any{"recordCount": len(event.Records)}
	if len(event.Records) == 0 {
		return extras
	}
	// The handler reads only the first record.
	record := event.Records[0].SNS
	setIfText(extras, "snsMessageId", record.MessageID)

	var notification struct {
		NotificationType any `json:"notificationType"`
		EventType        any `json:"eventType"`
		Mail             struct {
			MessageID any `json:"messageId"`
		} `json:"mail"`
	}
	// On an error the fields keep their zero values, and nothing is added.
	_ = json.Unmarshal([]byte(record.Message), &notification)
	setIfText(extras, "notificationType", notification.NotificationType)
	setIfText(extras, "eventType", notification.EventType)
	setIfText(extras, "mailMessageId", notification.Mail.MessageID)
	return extras
}

// setIfText adds value under key only when it is a string with something in
// it. A field of another type could hold anything, an address included.
func setIfText(extras map[string]any, key string, value any) {
	if text, ok := value.(string); ok && text != "" {
		extras[key] = text
	}
}
