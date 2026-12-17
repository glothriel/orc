// The control plane file of the loki script plugin. Names are bare: the loader
// registers the node type loki.query, the event type loki.alert, the proxy
// loki and subjects loki:<service>.
export const configSchema = {
  type: "object", additionalProperties: false, required: ["url", "api_key"],
  properties: {
    url:            { type: "string", format: "uri", description: "Base URL of Loki." },
    api_key:        { type: "string", format: "ref", description: "Secret ref of the API key." },
    webhook_secret: { type: "string", format: "ref", description: "Secret ref of the HMAC secret of the webhook." },
  },
};

export const eventTypes = {
  alert: {
    summary: "A Loki ruler alert fired",
    data: { type: "object", properties: { rule: { type: "string" }, labels: { type: "object" } } },
  },
};

// The key stays on the control plane; the proxy is read only.
export const proxies = {
  loki: {
    url: (cfg) => cfg.url,
    prepare(cfg, { req, secret, refuse }) {
      const ok = req.path.startsWith("/loki/api/v1/query") || req.path === "/prometheus/api/v1/alerts";
      if (req.method !== "GET" || !ok) refuse("read only");
      req.headers["authorization"] = "Bearer " + secret(cfg.api_key);
    },
  },
};

// POST /hooks/loki. With poll exported, the hook names the alert and diff
// turns it into an event.
export function hook(cfg, { headers, body, secret, hmacSha256 }) {
  if (hmacSha256(secret(cfg.webhook_secret), body) !== headers["x-signature"]) {
    return { status: 401, message: "bad signature" };
  }
  const a = JSON.parse(body);
  return { entities: [{ kind: "alert", id: a.labels.alertname + ":" + a.labels.service }] };
}

const snapshot = (a) => ({ rule: a.labels.alertname, labels: a.labels, state: a.state, activeAt: a.activeAt });

export const poll = {
  interval: "30s",
  async run(cfg, cursor, { fetch }) {
    const r = await fetch("loki", "/prometheus/api/v1/alerts");
    return {
      entities: r.json().data.alerts.map((a) => ({
        kind: "alert", id: a.labels.alertname + ":" + a.labels.service, data: snapshot(a),
      })),
      cursor: null, // the API has no "since": the host diffs snapshots
    };
  },
};

// Called by the host for a ref from hook.
export async function fetch(cfg, ref, { fetch }) {
  const r = await fetch("loki", "/prometheus/api/v1/alerts");
  const a = r.json().data.alerts.find((x) => x.labels.alertname + ":" + x.labels.service === ref.id);
  return { data: snapshot(a) };
}

export function diff(prev, cur) {
  // A resolved alert leaves /alerts and is never seen as gone: its snapshot
  // stays "firing". A re-fire is told by its new activeAt.
  const isNew = !prev || prev.data.activeAt !== cur.data.activeAt;
  if (cur.data.state !== "firing" || !isNew) return [];
  return [{
    type: "alert", subject: "loki:" + cur.data.labels.service,
    data: { rule: cur.data.rule, labels: cur.data.labels },
    dedupeKey: cur.id + "@" + cur.data.activeAt,
  }];
}

export const nodes = {
  query: {
    summary: "Runs a LogQL range query",
    params: {
      type: "object", additionalProperties: false, required: ["logql"],
      properties: { logql: { type: "string", description: "The LogQL query." } },
    },
    ports: ["found", "empty"],
    async run(cfg, params, { fetch }) {
      const r = await fetch("loki", "/loki/api/v1/query_range?query=" + encodeURIComponent(params.logql));
      const lines = r.json().data.result.flatMap((s) => s.values.map((v) => v[1]));
      return { port: lines.length ? "found" : "empty", output: { lines: lines.slice(0, 200) } };
    },
  },
};
