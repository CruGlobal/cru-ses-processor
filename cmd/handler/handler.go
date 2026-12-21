package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sns"

	"github.com/CruGlobal/cru-ses-processor/internal/metrics"
	"github.com/CruGlobal/cru-ses-processor/internal/sesmessage"
)

// publisher is the one SNS call the handler makes. *sns.Client implements it.
type publisher interface {
	Publish(ctx context.Context, params *sns.PublishInput, optFns ...func(*sns.Options)) (*sns.PublishOutput, error)
}

// metricSender sends one metric to Datadog. *metrics.Sender implements it.
type metricSender interface {
	Send(m metrics.Metric) error
}

// processor handles SES notifications. It is built once, in main, and used
// for every invocation.
type processor struct {
	sns publisher
	// topicARN is the all-ses-events-filterable topic.
	topicARN string
	metrics  metricSender
	now      func() time.Time
}

// handle does the work for one SNS event: it publishes the SES notification
// to the filterable topic with message attributes added, and sends a Datadog
// metric for each recipient. A message that is not a bounce, complaint or
// delivery notification is skipped.
//
// SNS delivers one record per invocation, so only the first is read.
func (p *processor) handle(ctx context.Context, event events.SNSEvent) error {
	if len(event.Records) == 0 {
		return errors.New("the event has no records")
	}
	msg, err := sesmessage.Parse(event.Records[0].SNS.Message)
	if err != nil {
		return err
	}
	if msg == nil {
		return nil
	}
	attributes, err := msg.MessageAttributes()
	if err != nil {
		return err
	}

	// Metrics go first: writing them is local and quick, and they are still
	// wanted when the publish below fails. A metric that can't be sent is
	// logged, never returned, so it can't fail a notification that was
	// published.
	for _, m := range metrics.Build(msg, p.now()) {
		if err := p.metrics.Send(m); err != nil {
			slog.WarnContext(ctx, "metric not sent", "error", err.Error())
		}
	}

	_, err = p.sns.Publish(ctx, &sns.PublishInput{
		TargetArn:         aws.String(p.topicARN),
		Message:           aws.String(msg.Body()),
		MessageAttributes: attributes,
	})
	if err != nil {
		return fmt.Errorf("publish to the filterable topic: %w", err)
	}
	return nil
}
