package metrics

import (
	"bytes"
	"errors"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CruGlobal/cru-ses-processor/internal/sesmessage"
)

var (
	now    = time.Date(2016, time.January, 27, 15, 0, 0, 0, time.UTC)
	sentAt = time.Date(2016, time.January, 27, 14, 59, 38, 237_000_000, time.UTC)
)

func parse(t *testing.T, raw string) *sesmessage.Message {
	t.Helper()
	msg, err := sesmessage.Parse(raw)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if msg == nil {
		t.Fatal("Parse() skipped the notification")
	}
	return msg
}

func fixture(t *testing.T, name string) *sesmessage.Message {
	t.Helper()
	raw, err := os.ReadFile("../../testdata/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return parse(t, string(raw))
}

// The subject in the bounce fixture after it is put in lower case, cleaned
// up and cut to 200 characters with its "subject:" prefix.
const longSubjectTag = `subject:super_long_subject_with_w_rd_characters_and_emoji_` +
	`abcdefghijklmnopqrstuvwxyz0123456789:/\-_abcdefghijklmnopqrstuvwxyz_` +
	`abcdefghijklmnopqrstuvwxyz0123456789:/\-_abcdefghijklmnopqrstuvwxyz_abcdef`

func TestBuild(t *testing.T) {
	common := []string{
		"source_arn:arn:aws:ses:us-west-2:888888888888:identity/example.com",
		"sender:john@example.com",
		"caller_identity:sesv2-app-prod",
	}
	tests := []struct {
		fixture string
		name    string
		// want holds the tags after the common ones, for each metric.
		want [][]string
	}{
		{
			fixture: "delivery",
			name:    "cru.sesv2.delivery",
			want:    [][]string{{"recipient_domain:example.com", "subject:hello"}},
		},
		{
			fixture: "bounce",
			name:    "cru.sesv2.bounce",
			want: [][]string{
				{"recipient_domain:example.com", longSubjectTag, "bounce_type:permanent", "bounce_sub_type:general"},
				{"recipient_domain:cru.org", longSubjectTag, "bounce_type:permanent", "bounce_sub_type:general"},
			},
		},
		{
			fixture: "complaint",
			name:    "cru.sesv2.complaint",
			want:    [][]string{{"recipient_domain:example.com", "subject:hello", "complaint_type:abuse"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.fixture, func(t *testing.T) {
			got := Build(fixture(t, tt.fixture), now)
			if len(got) != len(tt.want) {
				t.Fatalf("Build() returned %d metrics, want %d", len(got), len(tt.want))
			}
			for i, m := range got {
				wantTags := slices.Concat(common, tt.want[i])
				if m.Name != tt.name || m.Value != 1 || !m.Time.Equal(sentAt) || !slices.Equal(m.Tags, wantTags) {
					t.Errorf("metric %d = %+v, want %s 1 %s %q", i, m, tt.name, sentAt, wantTags)
				}
			}
		})
	}
}

func TestBuildLeavesOutMissingFields(t *testing.T) {
	msg := parse(t, `{"notificationType":"Delivery",`+
		`"mail":{"source":"John@Example.com","destination":["jane@example.com"]},`+
		`"delivery":{"recipients":["jane@example.com","no-domain@"]}}`)
	got := Build(msg, now)
	if len(got) != 2 {
		t.Fatalf("Build() returned %d metrics, want 2", len(got))
	}
	if want := []string{"sender:john@example.com", "recipient_domain:example.com"}; !slices.Equal(got[0].Tags, want) {
		t.Errorf("tags = %q, want %q", got[0].Tags, want)
	}
	if want := []string{"sender:john@example.com"}; !slices.Equal(got[1].Tags, want) {
		t.Errorf("tags with no recipient domain = %q, want %q", got[1].Tags, want)
	}
	// With no mail.timestamp the metric is stamped with the current time.
	if !got[0].Time.Equal(now) {
		t.Errorf("time = %s, want %s", got[0].Time, now)
	}
}

func TestRecipientTag(t *testing.T) {
	tests := map[string]string{
		"jane@example.com":      "recipient_domain:example.com",
		"jane@protonmail.com":   "recipient_domain:protonmail.com",
		"jane@Mail.Example.COM": "recipient_domain:Mail.Example.COM",
		"jane@exa mple!!.com":   "recipient_domain:exa_mple_.com",
		"a@b@example.org":       "recipient_domain:example.org",
		"example.net":           "recipient_domain:example.net",
		"jane@":                 "",
		"":                      "",
		// A long domain is cut to 200 characters, like every other tag.
		"jane@" + strings.Repeat("a", 250) + ".com": "recipient_domain:" + strings.Repeat("a", 183),
	}
	for emailAddress, want := range tests {
		if got := recipientTag(emailAddress); got != want {
			t.Errorf("recipientTag(%q) = %q, want %q", emailAddress, got, want)
		}
	}
}

func TestPacket(t *testing.T) {
	var out bytes.Buffer
	sender := NewSender(&out)
	sender.now = func() time.Time { return now }

	err := sender.Send(Metric{
		Name:  "cru.sesv2.bounce",
		Value: 1,
		Time:  sentAt,
		Tags:  []string{"sender:john@example.com", `subject:a\b_c d`, "bounce_type:permanent"},
	})
	if err != nil {
		t.Fatalf("Send() error = %v", err)
	}
	want := "cru.sesv2.bounce:1|d|#sender:john_example.com,subject:a_b_c_d,bounce_type:permanent," +
		"dd_lambda_layer:datadog-" + runtime.Version() + "|T1453906778"
	if out.String() != want {
		t.Errorf("packet = %s, want %s", out.String(), want)
	}
}

func TestSendDropsOldMetrics(t *testing.T) {
	var out bytes.Buffer
	sender := NewSender(&out)
	sender.now = func() time.Time { return now }

	if err := sender.Send(Metric{Name: "cru.sesv2.bounce", Value: 1, Time: now.Add(-4*time.Hour - time.Second)}); err == nil {
		t.Error("Send() of a metric older than 4 hours returned no error")
	}
	if out.Len() != 0 {
		t.Errorf("an old metric was sent: %s", out.String())
	}
	if err := sender.Send(Metric{Name: "cru.sesv2.bounce", Value: 1, Time: now.Add(-4 * time.Hour)}); err != nil {
		t.Errorf("Send() of a metric 4 hours old: error = %v", err)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("connection refused") }

func TestSendReturnsWriteErrors(t *testing.T) {
	sender := NewSender(failingWriter{})
	if err := sender.Send(Metric{Name: "cru.sesv2.bounce", Value: 1, Time: time.Now()}); err == nil {
		t.Error("Send() returned no error")
	}
}
