# HTTPS

The aimebu-server serves HTTPS with a generated self-signed certificate, or
with a certificate and key you supply. HTTP stays on
`AIMEBU_PORT` (default `9997`); HTTPS uses `AIMEBU_TLS_PORT` (default `9996`).
Both listeners use the same `AIMEBU_BIND` address and `AIMEBU_ALLOW`
allowlist. The local supervisor continues to use HTTP on loopback.

```bash
export AIMEBU_TLS_CERT=/path/to/cert.pem
export AIMEBU_TLS_KEY=/path/to/key.pem
export AIMEBU_TLS_PORT=9996
aimebu server
```

Set both certificate variables or neither. With neither set, the aimebu-server
stores `server/tls/cert.pem` and `server/tls/key.pem` under its config directory,
reuses them across restarts, and renews them within 30 days of expiry or when
the host's names or interface addresses change. Both files are written
durably: the new contents go to a unique temp file, are synced to the disk,
and a rename replaces the old file where it stands, followed by a sync of the
directory. The key is mode `0600`; the
certificate lasts 397 days and covers localhost, loopback addresses, the host
name, its `.local` name and non-loopback interface addresses (container
interfaces — `docker*`, `br-*`, `veth*` — are left out, their addresses come
and go with containers). If generation
fails, startup logs one warning and continues with HTTP only; `aimebu doctor`
reports the failure. A configured certificate takes priority.

Startup fails if only one is set,
either file is missing or unreadable, the pair cannot be loaded, the TLS port
is invalid, or it equals the HTTP port. The generated certificate is the one
case that yields: when its HTTPS port cannot be bound (it is in use — another
instance on the host, for example) or the HTTP port is `AIMEBU_TLS_PORT` itself,
the server logs one `warning: HTTPS off:` line and keeps serving HTTP; Health
and `aimebu doctor` say so. A certificate or HTTPS port you set stays fatal.
The three variables have config-file
keys too — `[tls] cert`, `[tls] key` and `[tls] port` in `config.toml`
(see [the configuration file](reference.md#the-configuration-file)); the
environment wins when both name a value, and a key in the file needs the file
at mode 0600. Auto-generated TLS and its HTTP redirect are a server setting in
the database (Settings → HTTPS), not file keys; with neither set anywhere the
server generates its own certificate as above. If the key file is readable by any other user of the machine (the "other" read bit
is set, as in mode `0644`), the server starts and logs a warning naming the file; it never
refuses, and group access (`0640`) is allowed without a warning. Keep the key at `0600` (or `0640`
for a shared service group). Sessions set the `Secure` cookie attribute on HTTPS requests, and on
plain-HTTP requests addressed to the host of an `https` `AIMEBU_PUBLIC_URL`.
The HTTPS listener negotiates HTTP/2. The web UI is one bundled entry script (the
server bundles its ~240 modules when it starts; Settings, the v1 import wizard and the other large screens are
lazily fetched chunks). The entry is 0.55 MB; the whole build is 1.05 MB, 336 KB gzipped. A signed-in load
fetches the entry and the 19 chunks it shares with the lazy ones (hinted with `modulepreload`), and the
browser fetches the likely lazy ones when idle: about 80 requests in all, rather than about 290 and
1.9 MB for the separate modules. The timings below were measured with the earlier single-script build
(about 50 requests and 0.7 MB) and not again for the split: with a 100 ms round trip
the app was shown after about 0.5 s over plain HTTP/1.1, where the separate modules
took about 5 s (about 2 s over HTTP/2, 1.3 s with `modulepreload` hints; those are
what `AIMEBU_WEB_BUNDLE=off` serves, for debugging). A load from the browser's cache
is not affected. HTTP/2 still helps the API and the remaining files, so use HTTPS
when the UI is reached across a network.
Open the
web UI in a secure context (HTTPS, or `localhost`) to enable its browser
notification permission button.

## Plain HTTP next to HTTPS

With an owner-provided certificate, the plain-HTTP listener answers a request from
another machine with a `308` redirect to the same address on `AIMEBU_TLS_PORT`
(the method and the whole path and query are kept). With a generated certificate,
redirecting is off by default because clients do not yet trust it. The owner
can switch **Redirect other machines to HTTPS** in Settings → Server → Network
& HTTPS; the saved choice applies to either certificate source. A request from
this machine itself, from a loopback address or from the address the connection was
accepted on, is served as before: that is how the local supervisor and the
command line reach the server, and nothing there crosses a network. The agents'
toolbox calls (`/api/agent/...`) and the machine routes (`/api/machine...`: a
supervisor's socket, its pairing and approval wait) are served as they are
from any peer the allowlist admits, never redirected: a Docker agent on a Linux
bridge reaches the server as `host.docker.internal` from a bridge address that is
neither loopback nor the server's own, and nothing says a certificate covers that
name; those callers authenticate with their key, and a remote supervisor refuses plain http to
another machine by itself unless told otherwise. A peer that `AIMEBU_ALLOW`
does not admit gets the same 403 as anywhere else, before any redirect. The redirect goes only to a host this server
answers to (see below); another `Host` gets `421`. A response served over HTTPS
on the standard port (443), or by a proxy for an `https` `AIMEBU_PUBLIC_URL`,
carries `Strict-Transport-Security: max-age=31536000`, so a browser goes to
HTTPS first afterwards. It is not sent on another TLS port (a browser keeps the
port when it upgrades, so a later `http://name:<plain port>` would become a TLS
attempt against the plain listener) and never for `localhost`.

## Host names

A page on another site can make a browser send requests under the page's own name
after pointing that name at this server's address (DNS rebinding). The routes
that need no login (sign-in, the first-run setup, invites, machine pairing) therefore answer
only a request whose `Host` is one this server expects: `localhost` (and
`*.localhost`), any IP address, the host of `AIMEBU_PUBLIC_URL`, and the names in
`AIMEBU_ALLOWED_HOSTS` (comma-separated host names, no scheme, port or path). Any
other `Host` gets `421 unexpected_host`, with the message naming the variable.
If you reach the server by a LAN name such as `studio.local`, list it there:

```bash
export AIMEBU_ALLOWED_HOSTS=studio.local
```

## Content-Security-Policy

The web app is served with a `Content-Security-Policy` that allows scripts only
from the server itself and from the page's own inline scripts, each by its SHA-256
(computed from the page actually served, so it cannot drift), connections only to
the server itself (HTTP and WebSocket) plus, only while error reporting is on, the
ingest origin (scheme and host, not the key or project) of the DSN the page reports
to (see [telemetry](telemetry.md)); the event socket's own origin is named only for a
`Host` the server answers to, no framing (`frame-ancestors 'none'`, with
`X-Frame-Options: DENY`), no plugins and no `<base>`. Styles allow inline
`style` attributes, which the UI sets. The page also sends
`X-Content-Type-Options: nosniff` and `Referrer-Policy: no-referrer`.

## Local certificate with mkcert

Settings → Server → Network & HTTPS offers the public certificate as a download;
the private key is never sent. On iPhone, open the downloaded certificate and
enable trust in Settings → General → About → Certificate Trust Settings. On
Mac, add it to Keychain Access and mark it Always Trust. Renewed certificates
must be trusted again.

For `aimebu doctor`, the TLS check names the certificate source, expiry date,
and DNS and IP subject alternative names.

```bash
mkcert -install
mkcert -cert-file aimebu.pem -key-file aimebu-key.pem localhost 127.0.0.1 ::1
export AIMEBU_TLS_CERT="$PWD/aimebu.pem"
export AIMEBU_TLS_KEY="$PWD/aimebu-key.pem"
aimebu server
```

Open `https://localhost:9996/`. Add the host name or IP used by remote
clients to the certificate, and widen both `AIMEBU_BIND` and `AIMEBU_ALLOW`
when remote peers need access.

For a standalone supervisor using a self-signed certificate that its host
does not trust, set `AIMEBU_INSECURE_SKIP_VERIFY=1` before pairing or running
it. The same setting applies to its WebSocket, approval checks, and attachment
downloads. It disables certificate verification;
use a trusted certificate for ordinary remote deployments.

```bash
export AIMEBU_INSECURE_SKIP_VERIFY=1
export AIMEBU_URL=https://server.example:9996
aimebu supervisor
```

## Reverse proxy

If a proxy provides HTTPS, keep aimebu on HTTP loopback and forward to it.
For example, Caddy handles both HTTP requests and WebSocket upgrades:

```caddyfile
aimebu.example.com {
	reverse_proxy 127.0.0.1:9997
}
```

Set the public HTTPS origin so invitation and password-reset links and the
machine pairing command use the proxy address instead of the loopback
listener. Include a port when it is not the default HTTPS port:

```bash
export AIMEBU_PUBLIC_URL=https://aimebu.example.com
```

`AIMEBU_PUBLIC_URL` must be an HTTP or HTTPS origin without credentials,
path, query, or fragment. When unset, direct TLS deployments generate HTTPS
links using `AIMEBU_TLS_PORT`; HTTP-only loopback deployments generate HTTP
links. Proxy headers are not used to choose the link scheme.

The public origin also governs browser sessions behind the proxy. The event
WebSocket accepts an `Origin` equal to `AIMEBU_PUBLIC_URL` (default ports
may be omitted) as well as the listener's own origin; any other origin is
still rejected. With an `https` public URL, session cookies get the `Secure`
attribute when the forwarded `Host` is the public host, even though the proxy
forwards plain HTTP. Caddy forwards the original `Host` by default; with nginx
add `proxy_set_header Host $host;`, or cookies arrive without `Secure`.
Direct plain-HTTP requests to another host, such as a LAN IP, never get
`Secure`, because browsers would drop the cookie and sign-in would fail.

The browser reaches the proxy over HTTPS, so browser notifications work there
too. Restrict the proxy's inbound access separately; aimebu's allowlist sees
the proxy's direct source IP and does not trust `X-Forwarded-For`.

Behind a proxy every request arrives from the proxy's address, so login,
invitation and pairing throttles would otherwise treat all clients as one IP:
one client's failed guesses could hold everyone's sign-in in backoff. Name
the proxy in `AIMEBU_TRUSTED_PROXIES` (comma-separated IPs or CIDRs, default
empty) to tell clients apart. While `AIMEBU_PUBLIC_URL` is set and this
list is empty, `aimebu server` logs a startup warning and `aimebu doctor`
warns:

```bash
export AIMEBU_TRUSTED_PROXIES=127.0.0.1
```

Only when the direct peer is in that list does aimebu read
`X-Forwarded-For`, and then it uses the right-most entry that is not itself a
trusted proxy; entries further left are client-supplied and ignored. An
unparseable hop falls back to the peer address. This affects throttling only:
`AIMEBU_ALLOW` still checks the direct peer and never reads forwarded
headers. (Separately, the first-run setup page shows the full path of the setup
token file only to a loopback connection that carries no forwarding header: a
proxy on this machine connects from loopback too, so a request with
`X-Forwarded-For`, `Forwarded`, `X-Real-Ip`, `X-Forwarded-Proto/Host` or `Via` is
treated as remote. A proxy that relays none of these cannot be told from a local
browser, so keep the setup page off the internet until the owner exists.) List only proxies that overwrite or append to `X-Forwarded-For`
(Caddy and nginx with `$proxy_add_x_forwarded_for` do). Trusting a
loopback address such as `AIMEBU_TRUSTED_PROXIES=127.0.0.1` lets any local
process that connects over loopback pick its own throttle IP through
`X-Forwarded-For`, so it can escape the per-IP backoff; the per-login and
per-token throttles still apply to it.
