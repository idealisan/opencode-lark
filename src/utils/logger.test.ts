import { describe, expect, it } from "vitest"
import { localTimestamp } from "./logger.js"

describe("localTimestamp", () => {
  it("renders local wall-clock time with the machine's UTC offset", () => {
    const date = new Date(2026, 10, 28, 22, 56, 25, 123)
    const text = localTimestamp(date)

    expect(text).toMatch(/^2026-11-28T22:56:25\.123[+-]\d{2}:\d{2}$/)
    expect(text.endsWith("Z")).toBe(false)

    const offset = -date.getTimezoneOffset()
    const sign = offset >= 0 ? "+" : "-"
    const hours = String(Math.floor(Math.abs(offset) / 60)).padStart(2, "0")
    expect(text.endsWith(`${sign}${hours}:${String(Math.abs(offset) % 60).padStart(2, "0")}`)).toBe(true)
  })
})
