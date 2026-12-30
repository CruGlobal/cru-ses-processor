package main

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-lambda-go/lambda"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/rollbar/rollbar-go"

	"github.com/CruGlobal/cru-ses-processor/internal/metrics"
)

const topicARN = "arn:aws:sns:us-east-1:123456789012:all-ses-events-filterable"

type fakePublisher struct {
	inputs []*sns.PublishInput
	err    error
}

func (f *fakePublisher) Publish(_ context.Context, input *sns.PublishInput, _ ...func(*sns.Options)) (*sns.PublishOutput, error) {
	f.inputs = append(f.inputs, input)
	return &sns.PublishOutput{}, f.err
}

type fakeMetrics struct {
	sent []metrics.Metric
	err  error
}

func (f *fakeMetrics) Send(m metrics.Metric) error {
	f.sent = append(f.sent, m)
	return f.err
}

// TestMain turns error reporting off, as it is wherever the Rollbar variables
// are not set.
func TestMain(m *testing.M) {
	rollbar.SetEnabled(false)
	os.Exit(m.Run())
}

func newTestProcessor() (*processor, *fakePublisher, *fakeMetrics) {
	publisher, sender := &fakePublisher{}, &fakeMetrics{}
	return &processor{sns: publisher, topicARN: topicARN, metrics: sender, now: time.Now}, publisher, sender
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("../../testdata/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// snsEvent is the JSON Lambda passes the function for one SNS message.
func snsEvent(t *testing.T, message string) []byte {
	t.Helper()
	event, err := json.Marshal(map[string]any{
		"Records": []any{map[string]any{
			"EventSource": "aws:sns",
			"Sns":         map[string]any{"MessageId": "sns-message-id", "Message": message},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return event
}

// invoke calls the handler the way the Lambda runtime does, through
// lambda.NewHandler and the error reporter, so it also checks the handler's
// signature and how it reads the event JSON.
func invoke(t *testing.T, p *processor, event []byte) error {
	t.Helper()
	_, err := lambda.NewHandler(reportErrors(p.handle)).Invoke(t.Context(), event)
	return err
}

func TestHandlePublishesAndSendsMetrics(t *testing.T) {
	p, publisher, sender := newTestProcessor()

	if err := invoke(t, p, snsEvent(t, fixture(t, "bounce"))); err != nil {
		t.Fatalf("Invoke() error = %v", err)
	}

	if len(publisher.inputs) != 1 {
		t.Fatalf("published %d messages, want 1", len(publisher.inputs))
	}
	input := publisher.inputs[0]
	if got := aws.ToString(input.TargetArn); got != topicARN {
		t.Errorf("TargetArn = %s, want %s", got, topicARN)
	}
	var published, original any
	if err := json.Unmarshal([]byte(aws.ToString(input.Message)), &published); err != nil {
		t.Fatalf("the published message is not JSON: %v", err)
	}
	if err := json.Unmarshal([]byte(fixture(t, "bounce")), &original); err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(t, published, original) {
		t.Error("the published message is not the notification that arrived")
	}
	wantAttributes := []string{
		"bounceSubType", "bounceType", "bouncedRecipients", "destination", "notificationType", "source",
	}
	gotAttributes := slices.Sorted(maps.Keys(input.MessageAttributes))
	if strings.Join(gotAttributes, ",") != strings.Join(wantAttributes, ",") {
		t.Errorf("message attributes = %v, want %v", gotAttributes, wantAttributes)
	}

	// One metric for each bounced recipient.
	if len(sender.sent) != 2 {
		t.Fatalf("sent %d metrics, want 2", len(sender.sent))
	}
	for _, m := range sender.sent {
		if m.Name != "cru.sesv2.bounce" {
			t.Errorf("metric name = %s, want cru.sesv2.bounce", m.Name)
		}
	}
}

func TestHandleReturnsThePublishError(t *testing.T) {
	p, publisher, sender := newTestProcessor()
	publisher.err = errors.New("Ohh noes!!!")

	err := invoke(t, p, snsEvent(t, fixture(t, "delivery")))
	if err == nil || !strings.Contains(err.Error(), "Ohh noes!!!") {
		t.Fatalf("Invoke() error = %v, want the publish error", err)
	}
	// The metrics were still sent.
	if len(sender.sent) != 1 {
		t.Errorf("sent %d metrics, want 1", len(sender.sent))
	}
}

func TestHandleIgnoresMetricErrors(t *testing.T) {
	p, publisher, sender := newTestProcessor()
	sender.err = errors.New("connection refused")

	if err := invoke(t, p, snsEvent(t, fixture(t, "delivery"))); err != nil {
		t.Fatalf("Invoke() error = %v", err)
	}
	if len(publisher.inputs) != 1 {
		t.Errorf("published %d messages, want 1", len(publisher.inputs))
	}
}

func TestHandleSkipsOtherNotificationTypes(t *testing.T) {
	p, publisher, sender := newTestProcessor()

	if err := invoke(t, p, snsEvent(t, `{"notificationType":"blah"}`)); err != nil {
		t.Fatalf("Invoke() error = %v", err)
	}
	if len(publisher.inputs) != 0 || len(sender.sent) != 0 {
		t.Errorf("published %d messages and sent %d metrics, want none", len(publisher.inputs), len(sender.sent))
	}
}

func TestHandleErrors(t *testing.T) {
	tests := map[string][]byte{
		"no records":           []byte(`{}`),
		"a message not JSON":   snsEvent(t, "not json"),
		"a notification short": snsEvent(t, `{"notificationType":"Delivery"}`),
	}
	for name, event := range tests {
		t.Run(name, func(t *testing.T) {
			p, publisher, sender := newTestProcessor()
			if err := invoke(t, p, event); err == nil {
				t.Error("Invoke() returned no error")
			}
			if len(publisher.inputs) != 0 || len(sender.sent) != 0 {
				t.Errorf("published %d messages and sent %d metrics, want none", len(publisher.inputs), len(sender.sent))
			}
		})
	}
}

func TestReportErrorsPanicsAgain(t *testing.T) {
	handler := reportErrors(func(context.Context, events.SNSEvent) error { panic("boom") })
	defer func() {
		if recover() == nil {
			t.Error("the panic was swallowed")
		}
	}()
	_ = handler(t.Context(), events.SNSEvent{})
}

func TestVerify(t *testing.T) {
	if err := verify(t.Context()); err != nil {
		t.Errorf("verify() error = %v", err)
	}
}

// TestParseCommandLine covers the ways the image starts this program. On
// Lambda, the function's image command (`bootstrap`, from Terraform's handler)
// follows the entry point, so it arrives as an argument. It must not stop the
// function from starting, and the verify gate would not notice if it did.
func TestParseCommandLine(t *testing.T) {
	cases := []struct {
		name   string
		args   []string
		verify bool
	}{
		{name: "on Lambda: the image command as an argument", args: []string{"bootstrap"}},
		{name: "no arguments", args: nil},
		{name: "the verify gate", args: []string{"-verify"}, verify: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseCommandLine(tc.args)
			if err != nil || got != tc.verify {
				t.Errorf("parseCommandLine(%q) = %v, %v; want %v, nil", tc.args, got, err, tc.verify)
			}
		})
	}

	if _, err := parseCommandLine([]string{"-nope"}); err == nil {
		t.Error("parseCommandLine accepted an unknown flag")
	}
}

func TestReportContext(t *testing.T) {
	event := func(message string) events.SNSEvent {
		return events.SNSEvent{Records: []events.SNSEventRecord{
			{SNS: events.SNSEntity{MessageID: "sns-message-id", Message: message}},
		}}
	}
	mailID := map[string]string{
		"bounce":    "00000137860315fd-34208509-5b74-41f3-95c5-22c1edc3c924-000000",
		"complaint": "000001378603177f-7a5433e7-8edb-42ae-af10-f0181f34d6ee-000000",
		"delivery":  "0000014644fe5ef6-9a483358-9170-4cb4-a269-f5dcdf415321-000000",
	}
	notificationType := map[string]string{"bounce": "Bounce", "complaint": "Complaint", "delivery": "Delivery"}

	tests := map[string]struct {
		event events.SNSEvent
		want  map[string]any
	}{
		"an SES event publishing message": {
			event: event(`{"eventType":"Send","mail":{"messageId":"mail-id","source":"john@example.com","destination":["jane@example.com"]}}`),
			want:  map[string]any{"recordCount": 1, "snsMessageId": "sns-message-id", "eventType": "Send", "mailMessageId": "mail-id"},
		},
		"no records": {
			event: events.SNSEvent{},
			want:  map[string]any{"recordCount": 0},
		},
		"identifier fields that are not strings": {
			event: event(`{"notificationType":{"source":"john@example.com"},"mail":{"messageId":["jane@example.com"]}}`),
			want:  map[string]any{"recordCount": 1, "snsMessageId": "sns-message-id"},
		},
		"a message that is not JSON": {
			event: event("not json john@example.com"),
			want:  map[string]any{"recordCount": 1, "snsMessageId": "sns-message-id"},
		},
		"a null message": {
			event: event("null"),
			want:  map[string]any{"recordCount": 1, "snsMessageId": "sns-message-id"},
		},
		"a mail that is not an object": {
			event: event(`{"notificationType":"Bounce","mail":"john@example.com"}`),
			want:  map[string]any{"recordCount": 1, "snsMessageId": "sns-message-id", "notificationType": "Bounce"},
		},
	}
	for name := range mailID {
		tests["a "+name+" notification"] = struct {
			event events.SNSEvent
			want  map[string]any
		}{
			event: event(fixture(t, name)),
			want: map[string]any{
				"recordCount":      1,
				"snsMessageId":     "sns-message-id",
				"notificationType": notificationType[name],
				"mailMessageId":    mailID[name],
			},
		}
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			got := reportContext(tt.event)
			if !maps.Equal(got, tt.want) {
				t.Errorf("reportContext() = %v, want %v", got, tt.want)
			}
			// No address may reach an error report.
			if encoded, _ := json.Marshal(got); strings.Contains(string(encoded), "@") {
				t.Errorf("reportContext() holds an address: %s", encoded)
			}
		})
	}
}

func jsonEqual(t *testing.T, a, b any) bool {
	t.Helper()
	left, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	right, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return string(left) == string(right)
}
