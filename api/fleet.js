import { verifyClerkSession } from "./_lib/clerk.js";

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

  if (!await verifyClerkSession(request.headers?.authorization)) {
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
