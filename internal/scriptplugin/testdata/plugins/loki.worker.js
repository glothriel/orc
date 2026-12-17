export const configSchema = {
  type: "object", additionalProperties: false,
  properties: { max_lines: { type: "integer", default: 300 } },
};

export const capabilities = {
  logs: {
    params: { type: "object", properties: { service: { type: "string" } } },
    proxies: ["loki"],
    tools: (p, cfg) => [],
  },
};

export const sandboxProxies = { loki: { env: (url, token) => ({ LOKI_ADDR: url }) } };
