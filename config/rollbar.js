'use strict'

import Rollbar from 'rollbar'
import { includes } from 'lodash'

// The SDK's own `timeout` option does not bound a stalled send on Node, so the
// wait for each report is capped here instead.
const REPORT_TIMEOUT_MS = 3000

// Flightdeck ties an error to a release by pipeline tag; candidate-<suffix> also
// matches the release-<suffix> tag a promote adds. DD_VERSION is that suffix in a
// pipeline build. Anything else (a local "dev" build) sends no code_version.
const codeVersion = /^(?:\d{4}-\d{2}-\d{2}-)?\d+$/.test(process.env.DD_VERSION || '')
  ? `candidate-${process.env.DD_VERSION}`
  : undefined

const rollbar = new Rollbar({
  // https://rollbar.com/docs/notifier/rollbar.js/#configuration-reference
  accessToken: process.env.ROLLBAR_ACCESS_TOKEN,
  // Full item URL. When unset, the SDK posts to api.rollbar.com
  endpoint: process.env.ROLLBAR_ENDPOINT,
  // Enable rollbar on staging and production
  enabled: includes(['staging', 'production'], process.env.ENVIRONMENT),
  payload: {
    environment: process.env.ENVIRONMENT,
    code_version: codeVersion,
    client: {
      javascript: {
        source_map_enabled: true,
        code_version: process.env.SOURCEMAP_VERSION,
        guess_uncaught_frames: true
      }
    }
  }
})

// Resolves when the report is sent, fails, or times out, and never rejects, so
// the caller always gets to rethrow its own error. Logs one line on failure.
const error = (...args) => new Promise(resolve => {
  let settled = false
  const settle = logLine => {
    if (settled) return
    settled = true
    clearTimeout(timer)
    if (logLine) console.error(JSON.stringify(logLine))
    resolve()
  }
  const timer = setTimeout(
    () => settle({ msg: 'error report timed out', timeout_ms: REPORT_TIMEOUT_MS }),
    REPORT_TIMEOUT_MS
  )
  try {
    rollbar.error(...args, err => settle(err && { msg: 'error report failed', error: err.message }))
  } catch (err) {
    settle({ msg: 'error report failed', error: err.message })
  }
})

export default { error }
