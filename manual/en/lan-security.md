# LAN and security

By default Ennote listens on `127.0.0.1` only. This page covers how to open it up safely and what
becomes your responsibility once you do.

## The default shape

```
browser ──HTTP──> ennogate (127.0.0.1:45131) ──HTTP──> ennoworker (loopback)
                  · password, cookie                · the only authority
                  · serves the static UI            · never listens publicly
```

The Worker **only ever listens on loopback**. It takes no part in accounts, tokens or cloud logic, so
a cloud failure cannot affect it.

## Exposing it to the LAN

Set the local password first — a non-loopback bind requires it to exist already:

```bash
ennote passwd    # or start on loopback and complete /setup in the browser
```

Then one flag is enough:

```bash
ennote start --lan
```

`--lan` satisfies all three gates for you: it binds every interface (`0.0.0.0`), declares
`ENNOTE_ALLOW_LAN=1`, and — when you supplied no certificate — has the gate generate a self-signed
one under `~/.ennote/tls/` and serve HTTPS. To open a single NIC instead:
`ennote start --lan -H 192.168.1.5`.

The three gates themselves, all required:

1. `ENNOTE_ALLOW_LAN=1` — binding a non-loopback address must be explicit, otherwise startup is
   **refused**
2. A local password is already set — without `~/.ennote/config/auth.json` startup is **refused** too.
   An unclaimed install is the only thing DNS rebinding could still take over, so this is checked
   before the bind
3. TLS — without a certificate you must also set `ENNOTE_ALLOW_INSECURE_LAN=1` (plaintext means the
   password and a 7-day cookie cross the network in the clear; only for a trusted network, briefly)

The manual form (your own certificate, TLS terminated by a reverse proxy, or an explicit plaintext
acknowledgment) still works:

```bash
ENNOTE_HOSTNAME=0.0.0.0 ENNOTE_ALLOW_LAN=1 \
ENNOTE_TLS_CERT=/path/cert.pem ENNOTE_TLS_KEY=/path/key.pem \
ennote start
```

### The generated certificate

- Location: `~/.ennote/tls/ennote.crt` and `ennote.key` (key mode `0600`, directory `0700`)
- SANs cover `localhost`, this host's name and its `.local` spelling, `127.0.0.1`/`::1`, and every
  address the host currently holds
- It is re-signed on the next start when it is near expiry (within 30 days), corrupt, or missing an
  address this host now has; otherwise it is reused
- Self-signed means the browser warns once ("untrusted issuer"): continue anyway, or import
  `ennote.crt` into the client's trust store. Encryption is unaffected and cookies still carry `Secure`
- An explicit `ENNOTE_TLS_CERT`/`ENNOTE_TLS_KEY` pair always wins; nothing is generated or overwritten

## Host validation: strict before setup, open after it

Every request's `Host` header is checked, to stop DNS rebinding: an attacker can point their own
domain at `127.0.0.1` and drive your browser against it. The rules depend on whether a password exists:

- **IP literals are always allowed**: `http://192.168.1.5:45131` works
- **loopback names are allowed**: `localhost`, `127.0.0.1`, `[::1]`
- **before a password is set**, any other hostname gets 403; `ENNOTE_GATE_ALLOWED_HOSTS` can admit
  extra names if you really need them at that stage
- **after a password is set**, any hostname works with no extra parameter:

```bash
# Once a password exists, this is enough
ENNOTE_HOSTNAME=0.0.0.0 ENNOTE_ALLOW_LAN=1 \
ENNOTE_TLS_CERT=/path/cert.pem ENNOTE_TLS_KEY=/path/key.pem \
ennote start
# and http://myhost.local:45131 just works
```

Why it can relax after setup: rebinding only ever bought two things — claiming an unpassworded
`/setup`, and riding the victim's session. The first is closed by "LAN requires a password" plus
`/setup` being loopback-only and single-shot. The second never worked: session cookies are host-only,
so the rebound origin receives none, login is rate-limited per client IP, and CSRF still compares
Origin to Host. What remains is a login page an attacker could already open by IP.

!!! note "The 0.6.0 allowlist requirement has been relaxed"
    Reaching `http://myhost.local:45131` used to require listing the hostname in
    `ENNOTE_GATE_ALLOWED_HOSTS` or it returned 403. Now any hostname works once a local password is
    set. The variable is still parsed, for the narrow case of wanting hostname access before setup.

## Credentials and keys

- Provider API keys live under `~/.ennote/config/` with mode `0600` and never reach the logs
- The local UI password is stored with bcrypt
- Session cookies carry `Secure` under TLS
- Login sessions live in `~/.ennote/config/sessions-<port>.json` (mode `0600`), so restarting the gate
  does not log you out. The file holds HMAC digests keyed by the password hash, never a replayable
  token
- Changing the password logs every browser out: `ennote passwd`, `ennote passwd --reset` and deleting
  `auth.json` by hand all do it, and so does setting the same password again (bcrypt uses a new salt
  each time). A long-lived connection that is already open — an SSE event stream — keeps running
  until it closes
- Every tool that fetches an external URL refuses private ranges, link-local addresses and cloud
  metadata endpoints

## Files and artifacts

- A writing tool call can only land inside the Project workspace (the root is canonicalised, so a
  symlink cannot walk you out)
- `~/.ennote` is a protected path: in degraded mode a shell command that references it is refused
- Artifacts and spill files are mode `0600`

## The cloud is optional

Ennote runs indefinitely with no network. Remote access, accounts and Relay are optional: when they
are unavailable, local startup, computation, persistence and LAN access are unaffected. That is a
constraint, not a best effort.

## Checklist before exposing Ennote to a LAN

- [ ] Set the local password (`ennote passwd`) before opening the LAN
- [ ] Use TLS; avoid `ENNOTE_ALLOW_INSECURE_LAN`
- [ ] Make sure your router does not forward port 45131 to the internet — Ennote is not designed for
      public exposure
- [ ] Glance at `~/.ennote/logs/ennote.log` now and then
