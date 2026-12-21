// Package metrics turns an SES notification into Datadog distribution metrics
// and sends them to the Datadog Lambda extension.
package metrics

import (
	"regexp"
	"strings"
	"time"

	"github.com/CruGlobal/cru-ses-processor/internal/sesmessage"
)

// Metric names. Dashboards and monitors read them, so don't rename them.
const (
	bounceMetric    = "cru.sesv2.bounce"
	complaintMetric = "cru.sesv2.complaint"
	deliveryMetric  = "cru.sesv2.delivery"
)

// maxTagLength is the longest tag Datadog keeps, counting the "name:" prefix.
const maxTagLength = 200

// Metric is one distribution point.
type Metric struct {
	Name  string
	Value float64
	Time  time.Time
	Tags  []string
}

// Build returns one metric for each recipient the notification is about. Each
// is stamped with the time the mail was sent, or now when the notification
// has no usable timestamp.
func Build(msg *sesmessage.Message, now time.Time) []Metric {
	name := metricName(msg.NotificationType)
	sentAt := mailTime(msg, now)
	recipients := msg.RecipientEmails()

	metrics := make([]Metric, 0, len(recipients))
	for _, emailAddress := range recipients {
		tags := make([]string, 0, 8)
		for _, t := range []string{
			tag("source_arn", msg.Mail.SourceArn, nil),
			tag("sender", msg.Mail.Source, nil),
			tag("caller_identity", msg.Mail.CallerIdentity, nil),
			recipientTag(emailAddress),
			subjectTag(msg),
			bounceTag("bounce_type", msg, func(b *sesmessage.Bounce) *string { return b.BounceType }),
			bounceTag("bounce_sub_type", msg, func(b *sesmessage.Bounce) *string { return b.BounceSubType }),
			complaintTypeTag(msg),
		} {
			if t != "" {
				tags = append(tags, t)
			}
		}
		metrics = append(metrics, Metric{Name: name, Value: 1, Time: sentAt, Tags: tags})
	}
	return metrics
}

func metricName(notificationType string) string {
	switch notificationType {
	case sesmessage.TypeBounce:
		return bounceMetric
	case sesmessage.TypeComplaint:
		return complaintMetric
	default:
		return deliveryMetric
	}
}

func mailTime(msg *sesmessage.Message, now time.Time) time.Time {
	if msg.Mail.Timestamp == nil {
		return now
	}
	sentAt, err := time.Parse(time.RFC3339Nano, *msg.Mail.Timestamp)
	if err != nil {
		return now
	}
	return sentAt
}

// tag builds "name:value" from a field of the notification, in lower case and
// cut to the length Datadog keeps. A missing field gives no tag.
func tag(name string, value *string, transform func(string) string) string {
	if value == nil {
		return ""
	}
	v := strings.ToLower(*value)
	if transform != nil {
		v = transform(v)
	}
	return truncate(name+":"+v, maxTagLength)
}

func subjectTag(msg *sesmessage.Message) string {
	if msg.Mail.CommonHeaders == nil {
		return ""
	}
	return tag("subject", msg.Mail.CommonHeaders.Subject, sanitizeTagValue)
}

func bounceTag(name string, msg *sesmessage.Message, field func(*sesmessage.Bounce) *string) string {
	if msg.Bounce == nil {
		return ""
	}
	return tag(name, field(msg.Bounce), nil)
}

func complaintTypeTag(msg *sesmessage.Message) string {
	if msg.Complaint == nil {
		return ""
	}
	return tag("complaint_type", msg.Complaint.ComplaintFeedbackType, nil)
}

// recipientTag tags the metric with the recipient's domain, never the whole
// address.
func recipientTag(emailAddress string) string {
	domain := emailAddress[strings.LastIndex(emailAddress, "@")+1:]
	if domain == "" {
		return ""
	}
	return truncate("recipient_domain:"+sanitizeTagValue(domain), maxTagLength)
}

var (
	notTagCharacter = regexp.MustCompile(`[^a-zA-Z0-9_\-:.\\/]`)
	underscores     = regexp.MustCompile(`__+`)
)

// sanitizeTagValue swaps every character Datadog doesn't allow in a tag for
// an underscore, then folds each run of underscores into one.
func sanitizeTagValue(value string) string {
	return underscores.ReplaceAllString(notTagCharacter.ReplaceAllString(value, "_"), "_")
}

// truncate cuts s to at most length characters.
func truncate(s string, length int) string {
	runes := []rune(s)
	if len(runes) <= length {
		return s
	}
	return string(runes[:length])
}
