import { verify } from "node:crypto";

let cachedKeys;

export async function verifyClerkSession(authorization) {
  const token = /^Bearer ([\w-]+\.[\w-]+\.[\w-]+)$/i.exec(typeof authorization === "string" ? authorization : "")?.[1];
  const publishableKey = /^pk_(?:test|live)_([\w-]+)$/.exec(process.env.NEXT_PUBLIC_CLERK_PUBLISHABLE_KEY?.trim() || "");
  if (!token || !publishableKey) return null;

  try {
    const frontendAPI = /^([a-z0-9.-]+)\$$/.exec(Buffer.from(publishableKey[1], "base64url").toString("utf8"))?.[1];
    if (!frontendAPI) return null;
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
        claims.sts === "pending") return null;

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
      if (!await refreshKeys()) return null;
    }
    let key = findKey();
    if (!key && Date.now() - cachedKeys.fetched >= 5_000) {
      // Unknown kid, likely a Clerk signing-key rotation: one rate-limited refresh, then retry.
      if (!await refreshKeys()) return null;
      key = findKey();
    }

    // Recheck expiry after any network delay, so a token that expired mid-fetch is rejected.
    if (claims.exp <= Date.now() / 1000) return null;
    const valid = Boolean(
      key && verify("RSA-SHA256", Buffer.from(`${header}.${payload}`), { key, format: "jwk" }, Buffer.from(signature, "base64url")),
    );
    return valid ? claims : null;
  } catch {
    return null;
  }
}
