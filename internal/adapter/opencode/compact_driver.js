'use strict';

// The in-container driver of an explicit compaction for OpenCode in the Docker
// variant (docs/adapter.md, "OpenCode in Docker"). The adapter starts the
// launcher once in command mode: the container's shell runs
// `node -e "$AIMEBU_OPENCODE_COMPACT_JS"`, so the driver rides a forwarded
// variable and never an argument list. The driver starts a private
// `opencode serve --pure` on a free loopback port with the password it was
// forwarded, refuses to go on when the server answers an unauthenticated
// request, measures the session's context, runs the summarize request, and
// prints exactly one JSON result line on stdout: {"ok":true,"before":n,
// "after":m} on success, {"error":class,"message":text} on a failure. The
// password is never printed and never reaches an argument list. The
// requests and the token model are the ones of the native compaction
// (compact.go).

const http = require('http');
const net = require('net');
const { spawn } = require('child_process');

const authUser = 'opencode';
const listenMarker = 'opencode server listening on ';
// Under the adapter's own three-minute bound: the launcher is stopped on the
// adapter's context first, so the driver's deadline is only the backstop for
// a step that hangs without the adapter noticing.
const totalLimitMs = 150000;
// maxResponseBytes matches the native compaction's cap on a response body
// (internal/adapter/opencode/compact.go, doJSON).
const maxResponseBytes = 4 * 1024 * 1024;
const stopGraceMs = 2000;

let server = null;
let finished = false;
let password = '';

class DriverError extends Error {
	constructor(kind, message) {
		super(message);
		this.kind = kind;
	}
}

// scrub keeps another program's error text out of the one result line unless
// it is short, and never lets the password through it.
function scrub(text) {
	let out = String(text === undefined || text === null ? '' : text).trim();
	if (password) {
		out = out.split(password).join('[redacted]');
	}
	return out.length > 200 ? out.slice(0, 200) : out;
}

function freePort() {
	return new Promise((resolve, reject) => {
		const probe = net.createServer();
		probe.unref();
		probe.on('error', reject);
		probe.listen(0, '127.0.0.1', () => {
			const port = probe.address().port;
			probe.close(() => resolve(port));
		});
	});
}

// startServer starts the headless server the way the native compaction does:
// the password stays in the environment, which `opencode serve` reads as the
// default of its --password option, and the configuration and the session
// database come from the same forwarded variables a turn gets.
function startServer(port) {
	return spawn('opencode', ['serve', '--pure', '--hostname', '127.0.0.1', '--port', String(port)],
		{ stdio: ['ignore', 'pipe', 'pipe'] });
}

function awaitListening(child, deadline) {
	return new Promise((resolve, reject) => {
		let out = '';
		let err = '';
		let settled = false;
		const settle = (fn, value) => {
			if (settled) return;
			settled = true;
			clearTimeout(timer);
			fn(value);
		};
		const timer = setTimeout(() => settle(reject, new DriverError('spawn',
			'the compaction server did not report its address in time')), Math.max(deadline - Date.now(), 1));
		child.stdout.on('data', chunk => {
			out = (out + chunk).slice(-8000);
			const at = out.indexOf(listenMarker);
			if (at >= 0) {
				const rest = out.slice(at + listenMarker.length).split('\n')[0].trim();
				settle(resolve, rest);
			}
		});
		child.stderr.on('data', chunk => { err = (err + chunk).slice(-4000); });
		child.on('error', error => settle(reject, new DriverError('spawn', scrub(error.message))));
		child.on('exit', code => settle(reject, new DriverError('spawn',
			'the compaction server ended before it listened (exit ' + code + '): ' + scrub(err))));
	});
}

function request(base, method, path, body, auth, deadline) {
	return new Promise((resolve, reject) => {
		const req = http.request(new URL(path, base), {
			method,
			headers: body === undefined ? {} : { 'content-type': 'application/json' },
			timeout: Math.max(deadline - Date.now(), 1),
		}, res => {
			let data = '';
			let bytes = 0;
			let tooLarge = false;
			res.setEncoding('utf8');
			// A response past the cap is refused, never cut short: a truncated
			// message list would parse as an error and fail the compaction.
			res.on('data', chunk => {
				if (tooLarge) return;
				bytes += Buffer.byteLength(chunk);
				if (bytes > maxResponseBytes) {
					tooLarge = true;
					req.destroy(new DriverError('http', 'the compaction server answered with more than ' +
						maxResponseBytes + ' bytes'));
					return;
				}
				data += chunk;
			});
			res.on('end', () => { if (!tooLarge) resolve({ status: res.statusCode, text: data }); });
		});
		req.on('timeout', () => req.destroy(new DriverError('http', 'the compaction server did not answer in time')));
		req.on('error', error => reject(error));
		if (auth) {
			req.setHeader('authorization', 'Basic ' + Buffer.from(auth.user + ':' + auth.password).toString('base64'));
		}
		if (body !== undefined) req.write(body);
		req.end();
	});
}

// contextSize is what the next request of the session would carry: the same
// figure the native compaction computes from a message's tokens.
function contextSize(message) {
	const info = (message && message.info) || {};
	const tokens = info.tokens || {};
	const cache = tokens.cache || {};
	return Number(tokens.input || 0) + Number(tokens.output || 0) + Number(tokens.reasoning || 0) +
		Number(cache.read || 0) + Number(cache.write || 0);
}

async function listMessages(base, session, query, auth, deadline) {
	const answer = await request(base, 'GET',
		'/session/' + encodeURIComponent(session) + '/message' + query, undefined, auth, deadline);
	if (answer.status < 200 || answer.status > 299) {
		const error = new DriverError('messages', 'the server answered ' + answer.status + ': ' + scrub(answer.text));
		error.status = answer.status;
		throw error;
	}
	let parsed;
	try {
		parsed = JSON.parse(answer.text);
	} catch {
		throw new DriverError('messages', 'the server answered something other than a message list');
	}
	if (!Array.isArray(parsed)) {
		throw new DriverError('messages', 'the server answered something other than a message list');
	}
	return parsed;
}

async function contextBefore(base, session, query, auth, deadline) {
	const messages = await listMessages(base, session, query, auth, deadline);
	for (let i = messages.length - 1; i >= 0; i--) {
		const info = (messages[i] && messages[i].info) || {};
		const tokens = info.tokens || {};
		if (info.role !== 'assistant' || info.summary || Number(tokens.output || 0) === 0) continue;
		return contextSize(messages[i]);
	}
	return 0;
}

async function summaryAfter(base, session, query, auth, deadline) {
	const messages = await listMessages(base, session, query, auth, deadline);
	for (let i = messages.length - 1; i >= 0; i--) {
		const info = (messages[i] && messages[i].info) || {};
		if (info.role === 'assistant' && info.summary) {
			return Number(((info.tokens || {}).output) || 0);
		}
	}
	return 0;
}

async function run() {
	password = process.env.OPENCODE_SERVER_PASSWORD || '';
	const session = process.env.AIMEBU_OPENCODE_COMPACT_SESSION || '';
	const provider = process.env.AIMEBU_OPENCODE_COMPACT_PROVIDER || '';
	const model = process.env.AIMEBU_OPENCODE_COMPACT_MODEL || '';
	const directory = process.env.AIMEBU_OPENCODE_COMPACT_DIRECTORY || '';
	if (!password || !session || !provider || !model) {
		return { error: 'usage', message: 'the compaction driver is missing its environment' };
	}
	const auth = { user: authUser, password };
	const deadline = Date.now() + totalLimitMs;
	const port = await freePort();
	server = startServer(port);
	const base = await awaitListening(server, deadline);
	// A server reachable on a loopback port must not run unauthenticated: the
	// probe carries no password and has to be refused.
	const probe = await request(base, 'GET', '/app', undefined, null, deadline);
	if (probe.status !== 401) {
		return { error: 'auth', message: 'the compaction server answered an unauthenticated request with ' +
			probe.status + '; compaction refuses to run against an unauthenticated server' };
	}
	const query = directory ? '?directory=' + encodeURIComponent(directory) : '';
	// The token figures are best effort, as in the native compaction: a failed
	// read reports 0 and never fails a compaction that the server confirmed.
	// A refused password is the exception: nothing is summarized with it.
	const before = await contextBefore(base, session, query, auth, deadline).catch(error => {
		if (error.status === 401 || error.status === 403) throw error;
		return 0;
	});
	const summarized = await request(base, 'POST',
		'/session/' + encodeURIComponent(session) + '/summarize' + query,
		JSON.stringify({ providerID: provider, modelID: model }), auth, deadline);
	if (summarized.status < 200 || summarized.status > 299) {
		return { error: 'summarize', message: 'the server answered ' + summarized.status + ': ' + scrub(summarized.text) };
	}
	if (summarized.text.trim() !== 'true') {
		return { error: 'summarize', message: 'the server did not confirm the compaction' };
	}
	const after = await summaryAfter(base, session, query, auth, deadline).catch(() => 0);
	return { ok: true, before, after };
}

// stopServer ends the headless server and escalates when the terminate does
// not stop it, then exits with the driver's own code.
function stopServer(code) {
	const child = server;
	if (!child || child.exitCode !== null || child.signalCode !== null) {
		process.exit(code);
		return;
	}
	child.once('exit', () => process.exit(code));
	child.kill('SIGTERM');
	setTimeout(() => { try { child.kill('SIGKILL'); } catch { /* already gone */ } }, stopGraceMs);
}

function finish(record, code) {
	if (finished) return;
	finished = true;
	process.stdout.write(JSON.stringify(record) + '\n', () => stopServer(code));
}

const overall = setTimeout(() => finish({ error: 'timeout', message: 'the compaction ran out of time' }, 1), totalLimitMs);

run().then(result => {
	clearTimeout(overall);
	finish(result, result.error ? 1 : 0);
}, error => {
	clearTimeout(overall);
	const kind = error instanceof DriverError ? error.kind : 'internal';
	finish({ error: kind, message: scrub(error && error.message ? error.message : String(error)) }, 1);
});
