// WebAuthn ceremony helpers: base64url <-> ArrayBuffer conversion and the
// create()/get() flows against the Phase 1 backend endpoints.

function b64urlToBuf(s: string): ArrayBuffer {
  s = s.replace(/-/g, "+").replace(/_/g, "/");
  const pad = s.length % 4 ? 4 - (s.length % 4) : 0;
  s += "=".repeat(pad);
  const bin = atob(s);
  const buf = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) buf[i] = bin.charCodeAt(i);
  return buf.buffer;
}

function bufToB64url(buf: ArrayBuffer): string {
  const bytes = new Uint8Array(buf);
  let bin = "";
  for (const b of bytes) bin += String.fromCharCode(b);
  return btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

/** Run the registration ceremony. Returns the one-time recovery code. */
export async function enrollPasskey(setupToken: string): Promise<string> {
  const begin = await fetch("/api/auth/register/begin", {
    method: "POST",
    headers: { "X-Setup-Token": setupToken },
  });
  if (!begin.ok) {
    throw new Error("Registration unavailable (already enrolled, or wrong/disabled setup token).");
  }
  const options = (await begin.json()).publicKey;
  options.challenge = b64urlToBuf(options.challenge);
  options.user.id = b64urlToBuf(options.user.id);
  if (options.excludeCredentials) {
    options.excludeCredentials.forEach((c: { id: string | ArrayBuffer }) => {
      c.id = b64urlToBuf(c.id as string);
    });
  }

  const cred = (await navigator.credentials.create({ publicKey: options })) as PublicKeyCredential;
  const att = cred.response as AuthenticatorAttestationResponse;
  const body = {
    id: cred.id,
    rawId: bufToB64url(cred.rawId),
    type: cred.type,
    response: {
      attestationObject: bufToB64url(att.attestationObject),
      clientDataJSON: bufToB64url(att.clientDataJSON),
      transports: att.getTransports ? att.getTransports() : [],
    },
    clientExtensionResults: cred.getClientExtensionResults(),
  };

  const finish = await fetch("/api/auth/register/finish", {
    method: "POST",
    headers: { "X-Setup-Token": setupToken, "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  const res = await finish.json();
  if (!finish.ok) throw new Error(res.error || "Enrollment failed");
  return res.recovery_code as string;
}

/** Run the login (assertion) ceremony. */
export async function loginPasskey(): Promise<void> {
  const begin = await fetch("/api/auth/login/begin", { method: "POST" });
  if (!begin.ok) throw new Error("No passkey enrolled yet.");
  const options = (await begin.json()).publicKey;
  options.challenge = b64urlToBuf(options.challenge);
  if (options.allowCredentials) {
    options.allowCredentials.forEach((c: { id: string | ArrayBuffer }) => {
      c.id = b64urlToBuf(c.id as string);
    });
  }

  const assertion = (await navigator.credentials.get({ publicKey: options })) as PublicKeyCredential;
  const asr = assertion.response as AuthenticatorAssertionResponse;
  const body = {
    id: assertion.id,
    rawId: bufToB64url(assertion.rawId),
    type: assertion.type,
    response: {
      authenticatorData: bufToB64url(asr.authenticatorData),
      clientDataJSON: bufToB64url(asr.clientDataJSON),
      signature: bufToB64url(asr.signature),
      userHandle: asr.userHandle ? bufToB64url(asr.userHandle) : null,
    },
    clientExtensionResults: assertion.getClientExtensionResults(),
  };

  const finish = await fetch("/api/auth/login/finish", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  if (!finish.ok) {
    const res = await finish.json().catch(() => ({}));
    throw new Error(res.error || "Login failed");
  }
}
