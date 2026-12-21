// Package sesmessage reads an SES notification and builds the SNS message that
// is published to the all-ses-events-filterable topic.
//
// The message attribute names and values are a public contract: other teams'
// SNS subscription filter policies read them. README.md lists them. Add
// attributes, but never rename or drop one.
package sesmessage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sns/types"
)

// The notification types this app handles. Anything else is skipped.
const (
	TypeBounce    = "Bounce"
	TypeComplaint = "Complaint"
	TypeDelivery  = "Delivery"
)

var validTypes = []string{TypeBounce, TypeComplaint, TypeDelivery}

// SNS message attribute data types.
const (
	dataTypeString      = "String"
	dataTypeStringArray = "String.Array"
)

// Message is one SES notification.
// See https://docs.aws.amazon.com/ses/latest/DeveloperGuide/notification-contents.html
type Message struct {
	NotificationType string     `json:"notificationType"`
	Mail             *Mail      `json:"mail"`
	Bounce           *Bounce    `json:"bounce"`
	Complaint        *Complaint `json:"complaint"`
	Delivery         *Delivery  `json:"delivery"`

	// body is the notification as it arrived, with insignificant spaces
	// removed. It is published as is, so no field is lost or reordered.
	body string
}

// Mail is the notification's mail object. Pointers tell a missing field from
// an empty one.
type Mail struct {
	Timestamp      *string        `json:"timestamp"`
	Source         *string        `json:"source"`
	SourceArn      *string        `json:"sourceArn"`
	CallerIdentity *string        `json:"callerIdentity"`
	Destination    []string       `json:"destination"`
	CommonHeaders  *CommonHeaders `json:"commonHeaders"`
}

// CommonHeaders holds the mail headers SES lifts out of the message.
type CommonHeaders struct {
	Subject *string `json:"subject"`
}

// Recipient is one bounced or complained recipient.
type Recipient struct {
	EmailAddress string `json:"emailAddress"`
}

// Bounce is the notification's bounce object.
type Bounce struct {
	BounceType        *string     `json:"bounceType"`
	BounceSubType     *string     `json:"bounceSubType"`
	BouncedRecipients []Recipient `json:"bouncedRecipients"`
}

// Complaint is the notification's complaint object.
type Complaint struct {
	ComplaintFeedbackType *string     `json:"complaintFeedbackType"`
	ComplainedRecipients  []Recipient `json:"complainedRecipients"`
}

// Delivery is the notification's delivery object.
type Delivery struct {
	Recipients []string `json:"recipients"`
}

// Parse reads the JSON of an SNS record's Message. It returns a nil Message
// and no error when the JSON is not a bounce, complaint or delivery
// notification: the caller skips those. It returns an error when the text is
// not JSON, or when a notification lacks a field the SNS message needs.
func Parse(raw string) (*Message, error) {
	// Check the type before decoding the rest, so a message of another kind
	// is skipped whatever its other fields look like.
	var probe any
	if err := json.Unmarshal([]byte(raw), &probe); err != nil {
		return nil, fmt.Errorf("parse SES notification: %w", err)
	}
	object, _ := probe.(map[string]any)
	notificationType, _ := object["notificationType"].(string)
	if !slices.Contains(validTypes, notificationType) {
		return nil, nil
	}

	var msg Message
	if err := json.Unmarshal([]byte(raw), &msg); err != nil {
		return nil, fmt.Errorf("parse SES %s notification: %w", notificationType, err)
	}
	var body bytes.Buffer
	if err := json.Compact(&body, []byte(raw)); err != nil {
		return nil, fmt.Errorf("parse SES %s notification: %w", notificationType, err)
	}
	msg.body = body.String()

	if err := msg.validate(); err != nil {
		return nil, fmt.Errorf("SES %s notification: %w", notificationType, err)
	}
	return &msg, nil
}

// validate checks for the fields the message attributes are built from. SNS
// rejects an attribute with no value, so a notification without one of them
// can't be published.
func (m *Message) validate() error {
	switch {
	case m.Mail == nil:
		return errors.New("mail is missing")
	case m.Mail.Source == nil:
		return errors.New("mail.source is missing")
	case m.Mail.Destination == nil:
		return errors.New("mail.destination is missing")
	}

	switch m.NotificationType {
	case TypeBounce:
		switch {
		case m.Bounce == nil:
			return errors.New("bounce is missing")
		case m.Bounce.BounceType == nil:
			return errors.New("bounce.bounceType is missing")
		case m.Bounce.BounceSubType == nil:
			return errors.New("bounce.bounceSubType is missing")
		case m.Bounce.BouncedRecipients == nil:
			return errors.New("bounce.bouncedRecipients is missing")
		}
	case TypeComplaint:
		switch {
		case m.Complaint == nil:
			return errors.New("complaint is missing")
		case m.Complaint.ComplainedRecipients == nil:
			return errors.New("complaint.complainedRecipients is missing")
		}
	case TypeDelivery:
		switch {
		case m.Delivery == nil:
			return errors.New("delivery is missing")
		case m.Delivery.Recipients == nil:
			return errors.New("delivery.recipients is missing")
		}
	}
	return nil
}

// Body is the notification JSON to publish.
func (m *Message) Body() string {
	return m.body
}

// RecipientEmails lists the addresses the notification is about: the bounced,
// complained or delivered recipients.
func (m *Message) RecipientEmails() []string {
	switch m.NotificationType {
	case TypeBounce:
		return emailAddresses(m.Bounce.BouncedRecipients)
	case TypeComplaint:
		return emailAddresses(m.Complaint.ComplainedRecipients)
	default:
		return m.Delivery.Recipients
	}
}

// MessageAttributes builds the SNS message attributes subscribers filter on.
func (m *Message) MessageAttributes() (map[string]types.MessageAttributeValue, error) {
	destination, err := stringArray(m.Mail.Destination)
	if err != nil {
		return nil, err
	}
	attributes := map[string]types.MessageAttributeValue{
		"notificationType": stringAttribute(m.NotificationType),
		"source":           stringAttribute(*m.Mail.Source),
		"destination":      destination,
	}

	switch m.NotificationType {
	case TypeBounce:
		attributes["bounceType"] = stringAttribute(*m.Bounce.BounceType)
		attributes["bounceSubType"] = stringAttribute(*m.Bounce.BounceSubType)
		if attributes["bouncedRecipients"], err = stringArray(emailAddresses(m.Bounce.BouncedRecipients)); err != nil {
			return nil, err
		}
	case TypeComplaint:
		if attributes["complainedRecipients"], err = stringArray(emailAddresses(m.Complaint.ComplainedRecipients)); err != nil {
			return nil, err
		}
		// Not every complaint has a feedback type.
		if feedbackType := m.Complaint.ComplaintFeedbackType; feedbackType != nil && *feedbackType != "" {
			attributes["complaintFeedbackType"] = stringAttribute(*feedbackType)
		}
	case TypeDelivery:
		if attributes["recipients"], err = stringArray(m.Delivery.Recipients); err != nil {
			return nil, err
		}
	}
	return attributes, nil
}

func emailAddresses(recipients []Recipient) []string {
	addresses := make([]string, len(recipients))
	for i, recipient := range recipients {
		addresses[i] = recipient.EmailAddress
	}
	return addresses
}

func stringAttribute(value string) types.MessageAttributeValue {
	return types.MessageAttributeValue{
		DataType:    aws.String(dataTypeString),
		StringValue: aws.String(value),
	}
}

// stringArray builds a String.Array attribute: a JSON array of strings.
func stringArray(values []string) (types.MessageAttributeValue, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	// Leave <, > and & as they are. An address like "Jane <jane@example.com>"
	// must reach subscribers unchanged, as it did from the Node.js version.
	enc.SetEscapeHTML(false)
	if err := enc.Encode(values); err != nil {
		return types.MessageAttributeValue{}, fmt.Errorf("encode message attribute: %w", err)
	}
	return types.MessageAttributeValue{
		DataType: aws.String(dataTypeStringArray),
		// Encode ends its output with a newline.
		StringValue: aws.String(string(bytes.TrimSuffix(buf.Bytes(), []byte("\n")))),
	}, nil
}
