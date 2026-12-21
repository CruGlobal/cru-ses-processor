package metrics

import (
	"context"
	"fmt"
	"io"
	"net"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// extensionAddress is where the Datadog Lambda extension listens for
// DogStatsD packets.
const extensionAddress = "127.0.0.1:8125"

// maxAge is how old a metric's timestamp may be. The extension refuses older
// points, so they are dropped here with a clear error instead.
const maxAge = 4 * time.Hour

// Sender writes metrics to the Datadog Lambda extension as DogStatsD packets.
//
// It writes the packets itself because each point must carry the time the
// mail was sent. Datadog's Go Lambda library (ddlambda.MetricWithTimestamp)
// drops the timestamp when the extension is running and stamps the point with
// the time of the call. The extension sends what it holds on its own schedule.
type Sender struct {
	w    io.Writer
	now  func() time.Time
	tags []string
}

// NewSender returns a Sender that writes one packet to w for each metric.
func NewSender(w io.Writer) *Sender {
	return &Sender{
		w:   w,
		now: time.Now,
		// Datadog's own libraries add this tag to every custom metric, to
		// show which runtime sent it.
		tags: []string{"dd_lambda_layer:datadog-" + runtime.Version()},
	}
}

// Dial returns a Sender connected to the Datadog Lambda extension. UDP has no
// handshake, so this succeeds whether or not the extension is listening.
func Dial(ctx context.Context) (*Sender, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "udp4", extensionAddress)
	if err != nil {
		return nil, fmt.Errorf("connect to the Datadog extension: %w", err)
	}
	return NewSender(conn), nil
}

// Send writes one metric.
func (s *Sender) Send(m Metric) error {
	if s.now().Sub(m.Time) > maxAge {
		return fmt.Errorf("metric %s not sent: its timestamp %s is older than %s",
			m.Name, m.Time.UTC().Format(time.RFC3339), maxAge)
	}
	if _, err := io.WriteString(s.w, packet(m, s.tags)); err != nil {
		return fmt.Errorf("send metric %s: %w", m.Name, err)
	}
	return nil
}

// notPacketTagCharacter matches what DogStatsD can't carry in a tag. An "@"
// in a sender address is one of them, so sender:john@example.com is sent as
// sender:john_example.com, as the Node.js Datadog library sent it.
var notPacketTagCharacter = regexp.MustCompile(`[^a-zA-Z0-9_\-:/.]`)

// packet formats a distribution point with a timestamp:
// name:value|d|#tag,tag|T<unix seconds>
func packet(m Metric, extraTags []string) string {
	var b strings.Builder
	b.WriteString(m.Name)
	b.WriteByte(':')
	b.WriteString(strconv.FormatFloat(m.Value, 'f', -1, 64))
	b.WriteString("|d")
	for i, t := range append(append([]string{}, m.Tags...), extraTags...) {
		if i == 0 {
			b.WriteString("|#")
		} else {
			b.WriteByte(',')
		}
		b.WriteString(notPacketTagCharacter.ReplaceAllString(t, "_"))
	}
	b.WriteString("|T")
	b.WriteString(strconv.FormatInt(m.Time.Unix(), 10))
	return b.String()
}
