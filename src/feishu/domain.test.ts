import { afterEach, describe, expect, it } from "vitest"
import { feishuOpenApiBase, resolveFeishuDomain } from "./domain.js"

describe("feishu domain", () => {
  const original = process.env.FEISHU_DOMAIN

  afterEach(() => {
    if (original === undefined) delete process.env.FEISHU_DOMAIN
    else process.env.FEISHU_DOMAIN = original
  })

  it("defaults to domestic Feishu", () => {
    delete process.env.FEISHU_DOMAIN
    expect(resolveFeishuDomain()).toBe("feishu")
    expect(feishuOpenApiBase()).toBe("https://open.feishu.cn/open-apis")
  })

  it("uses the Lark endpoints when FEISHU_DOMAIN=lark", () => {
    process.env.FEISHU_DOMAIN = "lark"
    expect(resolveFeishuDomain()).toBe("lark")
    expect(feishuOpenApiBase()).toBe("https://open.larksuite.com/open-apis")
  })
})
