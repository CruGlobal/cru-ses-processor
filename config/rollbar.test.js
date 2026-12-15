jest.mock('rollbar', () => jest.fn())

describe('rollbar config', () => {
  const originalEnv = process.env

  beforeEach(() => {
    process.env = { ...originalEnv }
  })

  afterAll(() => {
    process.env = originalEnv
  })

  // The notifier is built at module load, so load a fresh copy per case.
  const constructorOptions = () => {
    let Rollbar
    jest.isolateModules(() => {
      Rollbar = require('rollbar')
      require('./rollbar')
    })
    expect(Rollbar).toHaveBeenCalledTimes(1)
    return Rollbar.mock.calls[0][0]
  }

  it('sends reports to ROLLBAR_ENDPOINT when it is set', () => {
    process.env.ROLLBAR_ENDPOINT = 'http://127.0.0.1:9999/api/1/item/'

    expect(constructorOptions().endpoint).toBe('http://127.0.0.1:9999/api/1/item/')
  })

  it('leaves endpoint undefined when ROLLBAR_ENDPOINT is unset, so the SDK default applies', () => {
    delete process.env.ROLLBAR_ENDPOINT

    expect(constructorOptions().endpoint).toBeUndefined()
  })
})
