// The worker file of the loki script plugin: the control plane sends it to
// the workers that have plugins.loki in worker.yaml.
export const configSchema = {
  type: "object", additionalProperties: false,
  properties: {
    max_lines:       { type: "integer", default: 300 },
    default_minutes: { type: "integer", default: 15 },
  },
};

export const capabilities = {
  logs: {
    params: {
      type: "object", additionalProperties: false, required: ["service"],
      properties: { service: { type: "string" } },
    },
    proxies: ["loki"],
    tools: (p, cfg) => [{
      name: "query_logs",
      description: "Last lines of logs of " + p.service,
      inputSchema: { type: "object", properties: { minutes: { type: "integer" } } },
      async call({ minutes = cfg.default_minutes }, { tunnel }) {
        const q = encodeURIComponent('{service="' + p.service + '"}');
        const r = await tunnel.fetch("loki", "/loki/api/v1/query_range?query=" + q + "&since=" + minutes + "m");
        return r.json().data.result.flatMap((s) => s.values.map((v) => v[1])).slice(-cfg.max_lines).join("\n");
      },
    }],
  },
};

export const sandboxProxies = {
  loki: { env: (url, token) => ({ LOKI_ADDR: url, LOKI_BEARER_TOKEN: token }) },
};
