/**
 * Structured logger with namespace support.
 */

type LogLevel = "debug" | "info" | "warn" | "error"

const LOG_LEVELS: Record<LogLevel, number> = {
  debug: 0,
  info: 1,
  warn: 2,
  error: 3,
}

function getConfiguredLevel(): LogLevel {
  const env = process.env["OHMYOPENCLAW_LOG_LEVEL"]
  if (env && env in LOG_LEVELS) return env as LogLevel
  return "info"
}

/** Local wall-clock time with the machine's UTC offset, e.g. 2026-11-28T22:56:25.123+08:00. */
export function localTimestamp(date = new Date()): string {
  const pad = (value: number, width = 2) => String(value).padStart(width, "0")
  const offsetMinutes = -date.getTimezoneOffset()
  const sign = offsetMinutes >= 0 ? "+" : "-"
  const absoluteOffset = Math.abs(offsetMinutes)
  return (
    `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}` +
    `T${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}.` +
    `${pad(date.getMilliseconds(), 3)}` +
    `${sign}${pad(Math.floor(absoluteOffset / 60))}:${pad(absoluteOffset % 60)}`
  )
}

export interface Logger {
  debug(message: string, ...args: unknown[]): void
  info(message: string, ...args: unknown[]): void
  warn(message: string, ...args: unknown[]): void
  error(message: string, ...args: unknown[]): void
}

export function createLogger(namespace: string): Logger {
  const minLevel = LOG_LEVELS[getConfiguredLevel()]
  const prefix = `[${namespace}]`

  function log(level: LogLevel, message: string, args: unknown[]) {
    if (LOG_LEVELS[level] < minLevel) return
    const timestamp = localTimestamp()
    const tag = `${timestamp} ${level.toUpperCase().padEnd(5)} ${prefix}`
    if (args.length > 0) {
      console[level === "debug" ? "log" : level](`${tag} ${message}`, ...args)
    } else {
      console[level === "debug" ? "log" : level](`${tag} ${message}`)
    }
  }

  return {
    debug: (msg, ...a) => log("debug", msg, a),
    info: (msg, ...a) => log("info", msg, a),
    warn: (msg, ...a) => log("warn", msg, a),
    error: (msg, ...a) => log("error", msg, a),
  }
}
