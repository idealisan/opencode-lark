/**
 * Feishu (domestic) vs Lark (international) endpoint selection.
 *
 * Both platforms share the same SDK, but an app created on one cannot use the
 * other's `/callback/ws/endpoint`: doing so returns 1000040351
 * "Incorrect domain name".
 */

export type FeishuDomain = "feishu" | "lark"

export function resolveFeishuDomain(): FeishuDomain {
  const value = (process.env.FEISHU_DOMAIN ?? "").trim().toLowerCase()
  return value === "lark" || value === "international" ? "lark" : "feishu"
}

export function feishuOpenApiBase(): string {
  return resolveFeishuDomain() === "lark"
    ? "https://open.larksuite.com/open-apis"
    : "https://open.feishu.cn/open-apis"
}
