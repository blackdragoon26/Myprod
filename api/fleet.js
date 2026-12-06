import { verify } from "node:crypto";

let cachedKeys;

export default async function handler(request, response) {
  response.setHeader("Cache-Control", "no-store");
  if (request.method !== "GET") {
    response.setHeader("Allow", "GET");
    response.status(405).json({ error: "method not allowed" });
    return;
  }

  const collector = process.env.FLEET_COLLECTOR_URL?.trim();
  const token = process.env.FLEET_TOKEN;
  if (!collector || !token?.trim()) {
    response.status(503).json({ error: "Fleet collector is not configured" });
    return;
  }

  let url;
  try {
    url = new URL("/api/nodes", collector);
    if (url.protocol !== "https:") throw new Error("collector URL must use HTTPS");
    url.searchParams.set("token", token);
  } catch {
    response.status(503).json({ error: "Fleet collector configuration is invalid" });
    return;
  }

  if (!await hasClerkSession(request.headers?.authorization)) {
    response.status(401).json({ error: "Clerk sign-in required" });
    return;
  }

  try {
    const upstream = await fetch(url, {
      method: "GET",
      redirect: "error",
      signal: AbortSignal.timeout(6000),
    });
    if (!upstream.ok) throw new Error("collector request failed");
    const data = await upstream.json();
    const body = JSON.stringify(data);
    if (body.includes(JSON.stringify(token).slice(1, -1)) || body.includes(url.search.slice("?token=".length))) {
      throw new Error("collector response contains a credential");
    }
    response.status(200).json(data);
  } catch {
    response.status(502).json({ error: "Fleet collector is unavailable" });
  }
}

async function hasClerkSession(authorization) {
  const token = /^Bearer ([\w-]+\.[\w-]+\.[\w-]+)$/i.exec(authorization || "")?.[1];
  const publishableKey = /^pk_(?:test|live)_([\w-]+)$/.exec(process.env.NEXT_PUBLIC_CLERK_PUBLISHABLE_KEY?.trim());
  if (!token || !publishableKey) return false;

  try {
    const frontendAPI = /^([a-z0-9.-]+)\$$/.exec(Buffer.from(publishableKey[1], "base64url").toString("utf8"))?.[1];
    if (!frontendAPI) return false;
    const issuer = `https://${frontendAPI}`;
    const [header, payload, signature] = token.split(".");
    const { alg, kid } = JSON.parse(Buffer.from(header, "base64url"));
    const claims = JSON.parse(Buffer.from(payload, "base64url"));
    const origins = ["https://control.sankalpjha.dev", "https://myprod-control.vercel.app"];
    for (const hostname of [process.env.VERCEL_URL, process.env.VERCEL_BRANCH_URL]) {
      if (hostname) origins.push(`https://${hostname}`);
    }
    const now = Date.now() / 1000;
    if (alg !== "RS256" || typeof kid !== "string" || claims.iss !== issuer || !origins.includes(claims.azp) ||
        !Number.isFinite(claims.exp) || claims.exp <= now || !Number.isFinite(claims.nbf) || claims.nbf > now ||
        typeof claims.sid !== "string" || !claims.sid || typeof claims.sub !== "string" || !claims.sub ||
        claims.sts === "pending") return false;

    const refreshKeys = async () => {
      const jwks = await fetch(`${issuer}/.well-known/jwks.json`, {
        redirect: "error",
        signal: AbortSignal.timeout(4000),
      });
      if (!jwks.ok) return false;
      const { keys } = await jwks.json();
      if (!Array.isArray(keys)) return false;
      cachedKeys = { issuer, keys, fetched: Date.now(), expires: Date.now() + 60_000 };
      return true;
    };
    const findKey = () => cachedKeys.keys.find((candidate) => candidate.kid === kid && candidate.kty === "RSA");

    if (cachedKeys?.issuer !== issuer || cachedKeys.expires <= Date.now()) {
      if (!await refreshKeys()) return false;
    }
    let key = findKey();
    if (!key && Date.now() - cachedKeys.fetched >= 5_000) {
      // Unknown kid, likely a Clerk signing-key rotation: one rate-limited refresh, then retry.
      if (!await refreshKeys()) return false;
      key = findKey();
    }

    // Recheck expiry after any network delay, so a token that expired mid-fetch is rejected.
    if (claims.exp <= Date.now() / 1000) return false;
    return Boolean(key && verify("RSA-SHA256", Buffer.from(`${header}.${payload}`), { key, format: "jwk" }, Buffer.from(signature, "base64url")));
  } catch {
    return false;
  }
}
