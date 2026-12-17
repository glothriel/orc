export const configSchema = {
  type: "object", additionalProperties: false, required: ["url", "api_key"],
  properties: {
    url:       { type: "string", format: "uri", description: "Base URL of Loki." },
    api_key:   { type: "string", format: "ref", description: "Secret ref of the API key." },
    max_lines: { type: "integer", default: 300, description: "Lines per query." },
    labels:    { type: "object", properties: { team: { type: "string", default: "ops" } } },
  },
};

export const eventTypes = {
  alert: {
    summary: "A Loki alert fired.",
    data: { type: "object", properties: { rule: { type: "string", description: "The alert rule." } } },
  },
};

export const proxies = {
  loki: { url: (cfg) => cfg.url, prepare: (cfg, req) => req },
  push: { url: (cfg) => cfg.url, prepare: (cfg, req) => req },
};

export const nodes = {
  query: {
    params: { type: "object", additionalProperties: false, properties: { logql: { type: "string" } } },
    ports: ["found", "empty"],
    async run(cfg, params) { return { port: "found" }; },
  },
};
