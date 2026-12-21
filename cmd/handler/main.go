// Command handler is the cru-ses-processor Lambda function. SNS invokes it
// with every SES bounce, complaint and delivery notification Cru's mail
// produces. For each one it:
//
//  1. publishes the notification to the all-ses-events-filterable SNS topic,
//     with its interesting fields added as message attributes, so other apps
//     can subscribe with a filter policy;
//  2. sends a Datadog distribution metric for each recipient.
//
// The Dockerfile builds it as the bootstrap binary that Lambda's OS-only
// runtime runs.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"time"

	ddlambda "github.com/DataDog/dd-trace-go/contrib/aws/datadog-lambda-go/v2"
	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-lambda-go/lambda"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sns"

	"github.com/CruGlobal/cru-ses-processor/internal/metrics"
)

func main() {
	verifyOnly := flag.Bool("verify", false,
		"process a sample notification with no network calls, then exit")
	flag.Parse()

	// JSON lines on stdout. Lambda passes them to the Datadog extension, which
	// parses them into fields.
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	// slog.SetDefault also routes the log package through slog, at INFO. The
	// Datadog wrapper writes its own JSON lines, errors included, with the log
	// package, so send those straight to stdout to keep their level.
	log.SetOutput(os.Stdout)

	if *verifyOnly {
		if err := verify(context.Background()); err != nil {
			fmt.Fprintln(os.Stderr, "verify failed:", err)
			os.Exit(1)
		}
		fmt.Println("verify ok")
		return
	}

	setupErrorReporting()

	p, err := newProcessor(context.Background())
	if err != nil {
		slog.Error("the function can't start", "error", err.Error())
		os.Exit(1)
	}

	// The Datadog wrapper sends enhanced metrics and a trace for every call to
	// the Datadog extension the Dockerfile copies into /opt. Keep it on the
	// outside, so its trace records the error too.
	lambda.Start(ddlambda.WrapFunction(reportErrors(p.handle), nil))
}

// newProcessor builds the processor the function runs with. The secrets
// wrapper has put the app's SSM parameters in the environment by now.
func newProcessor(ctx context.Context) (*processor, error) {
	topicARN := os.Getenv("SNS_SES_EVENTS_FILTERABLE_ARN")
	if topicARN == "" {
		// Don't stop here: every later publish fails and is reported, which
		// says more than a function that won't start.
		slog.Error("SNS_SES_EVENTS_FILTERABLE_ARN is not set; " +
			"the function may be running without its SSM parameters")
	}

	// Lambda sets AWS_REGION. The default only matters outside Lambda.
	cfg, err := config.LoadDefaultConfig(ctx, config.WithDefaultRegion("us-east-1"))
	if err != nil {
		return nil, fmt.Errorf("load the AWS configuration: %w", err)
	}

	var sender metricSender
	sender, err = metrics.Dial(ctx)
	if err != nil {
		// Publishing matters more than metrics, so carry on without them.
		slog.Error("metrics are off", "error", err.Error())
		sender = metrics.NewSender(io.Discard)
	}

	return &processor{
		sns:      sns.NewFromConfig(cfg),
		topicARN: topicARN,
		metrics:  sender,
		now:      time.Now,
	}, nil
}

// verifySample is a small delivery notification for verify.
const verifySample = `{"notificationType":"Delivery",` +
	`"mail":{"source":"sender@example.com","destination":["recipient@example.com"]},` +
	`"delivery":{"recipients":["recipient@example.com"]}}`

// verify is the release-candidate check. This app has no stage environment,
// so the pipeline runs `bootstrap -verify` inside the candidate image, with
// no environment and no network, and a clean exit marks the candidate ready
// to promote. It runs the real handler on a sample notification, with the SNS
// call and the metrics replaced by stand-ins.
func verify(ctx context.Context) error {
	published := &discardPublisher{}
	p := &processor{
		sns:      published,
		topicARN: "verify",
		metrics:  metrics.NewSender(io.Discard),
		now:      time.Now,
	}
	event := events.SNSEvent{Records: []events.SNSEventRecord{{SNS: events.SNSEntity{Message: verifySample}}}}
	if err := p.handle(ctx, event); err != nil {
		return err
	}
	if published.calls != 1 {
		return fmt.Errorf("the handler published %d messages, want 1", published.calls)
	}
	return nil
}

// discardPublisher counts publishes and sends nothing.
type discardPublisher struct {
	calls int
}

func (d *discardPublisher) Publish(context.Context, *sns.PublishInput, ...func(*sns.Options)) (*sns.PublishOutput, error) {
	d.calls++
	return &sns.PublishOutput{}, nil
}
