const text = value => typeof value === 'string' ? value : undefined

const parseNotification = message => {
  try {
    return JSON.parse(message)
  } catch (e) {
    return undefined
  }
}

// Custom data for an error report: identifiers only. The SES notification holds
// the sender, every recipient, the subject and headers, so it is never sent.
// Runs in the error path, so it must not throw on any input.
export default function reportContext (lambdaEvent) {
  const records = Array.isArray(lambdaEvent?.Records) ? lambdaEvent.Records : []
  // The handler reads only the first record. Flat on purpose: the SDK turns
  // arrays in custom data into objects keyed "0", "1", ...
  const sns = records[0]?.Sns
  const notification = parseNotification(sns?.Message)
  return {
    recordCount: records.length,
    snsMessageId: text(sns?.MessageId),
    notificationType: text(notification?.notificationType),
    eventType: text(notification?.eventType),
    mailMessageId: text(notification?.mail?.messageId)
  }
}
