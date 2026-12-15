import http from 'http'
import https from 'https'
import { EventEmitter } from 'events'
import reportContext from '../handlers/report-context'

// config/__mocks__/rollbar.js shadows the `rollbar` package by name; these
// tests need the real SDK.
jest.unmock('rollbar')

const deliveryMessage = require('../tests/fixtures/delivery')

const TOKEN = 'dummy-token'
const DD_VERSION = '2026-11-03-10011'

describe('rollbar config, with the real SDK', () => {
  const originalEnv = process.env
  let server
  let requests
  let consoleError

  // Starts a local item endpoint. `respond` decides whether it ever answers.
  const listen = respond => new Promise(resolve => {
    requests = []
    server = http.createServer((req, res) => {
      const chunks = []
      req.on('data', chunk => chunks.push(chunk))
      req.on('end', () => {
        requests.push({
          method: req.method,
          url: req.url,
          headers: req.headers,
          body: JSON.parse(Buffer.concat(chunks).toString())
        })
        respond(res)
      })
    })
    server.listen(0, '127.0.0.1', () => resolve(`http://127.0.0.1:${server.address().port}/api/1/item/`))
  })

  const answer = res => {
    res.writeHead(200, { 'Content-Type': 'application/json' })
    res.end(JSON.stringify({ err: 0, result: { uuid: 'test' } }))
  }
  const neverAnswer = () => {}

  // The notifier is built at module load, so load a fresh copy per case.
  const loadConfig = env => {
    process.env = { ...originalEnv, ROLLBAR_ACCESS_TOKEN: TOKEN, ENVIRONMENT: 'production', DD_VERSION, ...env }
    let config
    jest.isolateModules(() => {
      config = require('./rollbar').default
    })
    return config
  }

  const report = config => config.error(
    'process-message error',
    new Error('boom'),
    reportContext({ Records: [{ Sns: { MessageId: 'sns-message-id', Message: JSON.stringify(deliveryMessage) } }] })
  )

  const loggedLines = () => consoleError.mock.calls.map(args => args.join(' '))

  beforeEach(() => {
    consoleError = jest.spyOn(console, 'error').mockImplementation(() => {})
  })

  afterEach(async () => {
    server.closeAllConnections()
    await new Promise(resolve => server.close(resolve))
    jest.restoreAllMocks()
    process.env = originalEnv
  })

  it('posts to ROLLBAR_ENDPOINT with the token, environment, code_version and identifiers only', async () => {
    const endpoint = await listen(answer)

    await report(loadConfig({ ROLLBAR_ENDPOINT: endpoint }))

    expect(requests).toHaveLength(1)
    const [{ method, url, headers, body }] = requests
    expect(method).toBe('POST')
    expect(url).toBe('/api/1/item/')
    expect(headers['x-rollbar-access-token']).toBe(TOKEN)
    expect(body.data.environment).toBe('production')
    expect(body.data.code_version).toBe('candidate-2026-11-03-10011')
    expect(body.data.custom).toEqual({
      recordCount: 1,
      snsMessageId: 'sns-message-id',
      notificationType: 'Delivery',
      mailMessageId: deliveryMessage.mail.messageId
    })
    const sent = JSON.stringify(body)
    for (const address of [deliveryMessage.mail.source, ...deliveryMessage.mail.destination]) {
      expect(sent).not.toContain(address)
    }
    expect(loggedLines()).toEqual([])
  })

  it('accepts a date-less build suffix as a code_version', async () => {
    const endpoint = await listen(answer)

    await report(loadConfig({ ROLLBAR_ENDPOINT: endpoint, DD_VERSION: '42' }))

    expect(requests[0].body.data.code_version).toBe('candidate-42')
  })

  it.each([
    ['missing', undefined],
    ['a local build', 'dev'],
    ['malformed', '2026-11-03-10011; rm -rf']
  ])('sends no code_version when DD_VERSION is %s', async (_, ddVersion) => {
    const endpoint = await listen(answer)

    await report(loadConfig({ ROLLBAR_ENDPOINT: endpoint, DD_VERSION: ddVersion }))

    expect(requests).toHaveLength(1)
    expect(requests[0].body.data).not.toHaveProperty('code_version')
  })

  it('stops waiting after 3 seconds when the endpoint never answers, and logs it', async () => {
    const endpoint = await listen(neverAnswer)
    const startedAt = Date.now()

    await report(loadConfig({ ROLLBAR_ENDPOINT: endpoint }))

    const elapsed = Date.now() - startedAt
    expect(elapsed).toBeGreaterThanOrEqual(2900)
    expect(elapsed).toBeLessThan(3500)
    expect(requests).toHaveLength(1)
    expect(loggedLines()).toEqual([JSON.stringify({ msg: 'error report timed out', timeout_ms: 3000 })])
  }, 10000)

  it('keeps the SDK default host when ROLLBAR_ENDPOINT is unset, and logs a failed send', async () => {
    await listen(answer)
    // Stands in for the network: the default host must never be contacted from a test.
    const request = jest.spyOn(https, 'request').mockImplementation(() => {
      const req = new EventEmitter()
      req.write = () => {}
      req.end = () => process.nextTick(() => req.emit('error', new Error('network blocked in tests')))
      return req
    })

    await report(loadConfig({ ROLLBAR_ENDPOINT: undefined }))

    expect(request).toHaveBeenCalledTimes(1)
    expect(request.mock.calls[0][0]).toMatchObject({ hostname: 'api.rollbar.com', path: '/api/1/item/' })
    expect(requests).toHaveLength(0)
    expect(loggedLines()).toEqual([JSON.stringify({ msg: 'error report failed', error: 'network blocked in tests' })])
  })
})
