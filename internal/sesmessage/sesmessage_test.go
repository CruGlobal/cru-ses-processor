package sesmessage

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("../../testdata/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// attribute is a message attribute as "DataType|StringValue".
func attribute(dataType, value string) string {
	return dataType + "|" + value
}

func TestMessageAttributes(t *testing.T) {
	tests := []struct {
		fixture string
		want    map[string]string
	}{
		{
			fixture: "delivery",
			want: map[string]string{
				"notificationType": attribute("String", "Delivery"),
				"source":           attribute("String", "john@example.com"),
				"destination":      attribute("String.Array", `["jane@example.com"]`),
				"recipients":       attribute("String.Array", `["jane@example.com"]`),
			},
		},
		{
			fixture: "bounce",
			want: map[string]string{
				"notificationType":  attribute("String", "Bounce"),
				"source":            attribute("String", "john@example.com"),
				"destination":       attribute("String.Array", `["jane@example.com","mary@example.com","richard@cru.org"]`),
				"bounceType":        attribute("String", "Permanent"),
				"bounceSubType":     attribute("String", "General"),
				"bouncedRecipients": attribute("String.Array", `["jane@example.com","richard@cru.org"]`),
			},
		},
		{
			fixture: "complaint",
			want: map[string]string{
				"notificationType":      attribute("String", "Complaint"),
				"source":                attribute("String", "john@example.com"),
				"destination":           attribute("String.Array", `["jane@example.com","mary@example.com","richard@example.com"]`),
				"complainedRecipients":  attribute("String.Array", `["richard@example.com"]`),
				"complaintFeedbackType": attribute("String", "abuse"),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.fixture, func(t *testing.T) {
			msg, err := Parse(fixture(t, tt.fixture))
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}
			attributes, err := msg.MessageAttributes()
			if err != nil {
				t.Fatalf("MessageAttributes() error = %v", err)
			}
			got := map[string]string{}
			for name, value := range attributes {
				got[name] = attribute(aws.ToString(value.DataType), aws.ToString(value.StringValue))
			}
			if !maps.Equal(got, tt.want) {
				t.Errorf("MessageAttributes() = %v, want %v", got, tt.want)
			}
		})
	}
}

// The published body is the notification that arrived: same fields, same
// order, same values, with only the spaces between them removed.
func TestBodyKeepsTheNotification(t *testing.T) {
	for _, name := range []string{"bounce", "complaint", "delivery"} {
		t.Run(name, func(t *testing.T) {
			raw := fixture(t, name)
			msg, err := Parse(raw)
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}
			var want bytes.Buffer
			if err := json.Compact(&want, []byte(raw)); err != nil {
				t.Fatal(err)
			}
			if msg.Body() != want.String() {
				t.Errorf("Body() = %s, want %s", msg.Body(), want.String())
			}
			if strings.Contains(msg.Body(), "\n") {
				t.Error("Body() still has line breaks")
			}
		})
	}
}

func TestParseSkipsOtherMessages(t *testing.T) {
	for _, raw := range []string{
		`{"notificationType":"blah"}`,
		`{"notificationType":"Received","mail":"not an object"}`,
		`{"notificationType":5}`,
		`{"eventType":"Send","mail":{"source":"john@example.com"}}`,
		`{}`,
		`"a string"`,
		`null`,
		`[]`,
	} {
		msg, err := Parse(raw)
		if msg != nil || err != nil {
			t.Errorf("Parse(%s) = %v, %v, want nil, nil", raw, msg, err)
		}
	}
}

func TestParseErrors(t *testing.T) {
	tests := map[string]string{
		"not JSON":                  `Successfully validated SNS topic for Amazon SES event publishing.`,
		"no mail":                   `{"notificationType":"Delivery","delivery":{"recipients":[]}}`,
		"no source":                 `{"notificationType":"Delivery","mail":{"destination":[]},"delivery":{"recipients":[]}}`,
		"no destination":            `{"notificationType":"Delivery","mail":{"source":"a@b.c"},"delivery":{"recipients":[]}}`,
		"no delivery":               `{"notificationType":"Delivery","mail":{"source":"a@b.c","destination":[]}}`,
		"no delivery recipients":    `{"notificationType":"Delivery","mail":{"source":"a@b.c","destination":[]},"delivery":{}}`,
		"no bounce":                 `{"notificationType":"Bounce","mail":{"source":"a@b.c","destination":[]}}`,
		"no bounce type":            `{"notificationType":"Bounce","mail":{"source":"a@b.c","destination":[]},"bounce":{"bounceSubType":"General","bouncedRecipients":[]}}`,
		"no bounce sub type":        `{"notificationType":"Bounce","mail":{"source":"a@b.c","destination":[]},"bounce":{"bounceType":"Permanent","bouncedRecipients":[]}}`,
		"no bounced recipients":     `{"notificationType":"Bounce","mail":{"source":"a@b.c","destination":[]},"bounce":{"bounceType":"Permanent","bounceSubType":"General"}}`,
		"no complaint":              `{"notificationType":"Complaint","mail":{"source":"a@b.c","destination":[]}}`,
		"no complained recipients":  `{"notificationType":"Complaint","mail":{"source":"a@b.c","destination":[]},"complaint":{}}`,
		"a field of the wrong type": `{"notificationType":"Delivery","mail":{"source":["a@b.c"],"destination":[]},"delivery":{"recipients":[]}}`,
	}
	for name, raw := range tests {
		t.Run(name, func(t *testing.T) {
			if msg, err := Parse(raw); err == nil {
				t.Errorf("Parse() = %v, nil, want an error", msg)
			}
		})
	}
}

func TestComplaintWithoutFeedbackType(t *testing.T) {
	msg, err := Parse(`{"notificationType":"Complaint","mail":{"source":"a@b.c","destination":["d@e.f"]},` +
		`"complaint":{"complainedRecipients":[{"emailAddress":"d@e.f"}]}}`)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	attributes, err := msg.MessageAttributes()
	if err != nil {
		t.Fatalf("MessageAttributes() error = %v", err)
	}
	if _, ok := attributes["complaintFeedbackType"]; ok {
		t.Error("complaintFeedbackType is set, want it left out")
	}
}

// Subscribers match on the exact text, so <, > and & must not be escaped.
func TestStringArrayKeepsAngleBrackets(t *testing.T) {
	msg, err := Parse(`{"notificationType":"Delivery",` +
		`"mail":{"source":"a@b.c","destination":["Jane & Co <jane@example.com>"]},` +
		`"delivery":{"recipients":["jane@example.com"]}}`)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	attributes, err := msg.MessageAttributes()
	if err != nil {
		t.Fatalf("MessageAttributes() error = %v", err)
	}
	want := `["Jane & Co <jane@example.com>"]`
	if got := aws.ToString(attributes["destination"].StringValue); got != want {
		t.Errorf("destination = %s, want %s", got, want)
	}
}
