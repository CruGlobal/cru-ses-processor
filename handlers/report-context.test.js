import reportContext from './report-context'

const bounceMessage = require('../tests/fixtures/bounce')
const complaintMessage = require('../tests/fixtures/complaint')
const deliveryMessage = require('../tests/fixtures/delivery')

const snsEvent = message => ({
  Records: [{ Sns: { MessageId: 'sns-message-id', Message: JSON.stringify(message) } }]
})

describe('reportContext(lambdaEvent)', () => {
  it.each([
    ['bounce', bounceMessage],
    ['complaint', complaintMessage],
    ['delivery', deliveryMessage]
  ])('keeps only identifiers from a %s notification', (_, message) => {
    const context = reportContext(snsEvent(message))

    expect(context).toEqual({
      recordCount: 1,
      snsMessageId: 'sns-message-id',
      notificationType: message.notificationType,
      mailMessageId: message.mail.messageId
    })
    expect(JSON.stringify(context)).not.toContain('@')
  })

  it('reads eventType from an SES event publishing message', () => {
    const context = reportContext(snsEvent({
      eventType: 'Send',
      mail: { messageId: 'mail-id', source: 'john@example.com', destination: ['jane@example.com'] }
    }))

    expect(context).toEqual({
      recordCount: 1,
      snsMessageId: 'sns-message-id',
      eventType: 'Send',
      mailMessageId: 'mail-id'
    })
  })

  it('reports the record count when the event has no records', () => {
    expect(reportContext({})).toEqual({ recordCount: 0 })
  })

  it('drops identifier fields that are not strings', () => {
    const context = reportContext(snsEvent({
      notificationType: { source: 'john@example.com' },
      mail: { messageId: ['jane@example.com'] }
    }))

    expect(JSON.stringify(context)).not.toContain('@')
  })

  it.each([
    undefined,
    null,
    'not an event',
    {},
    { Records: null },
    { Records: [null] },
    { Records: [{}] },
    { Records: [{ Sns: { MessageId: 'sns-message-id', Message: 'not json' } }] },
    { Records: [{ Sns: { Message: 'null' } }] },
    { Records: [{ Sns: { Message: { notificationType: 'Bounce' } } }] }
  ])('never throws, given %p', lambdaEvent => {
    expect(() => reportContext(lambdaEvent)).not.toThrow()
  })
})
