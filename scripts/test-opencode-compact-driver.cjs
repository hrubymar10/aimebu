// internal/adapter/opencode/compact_driver.js, the in-container driver of an
// explicit compaction for OpenCode in the Docker variant: run the way the
// adapter runs it (`node -e <source>`), against a fake `opencode serve`. The
// driver spawns the server itself, so the fake is a small node script the test
// writes where the driver's spawn points: the patched source runs
// `node <fake> serve …`, which needs no executable outside the image's own
// node (the test container's temporary folders are mounted noexec). The
// fixtures are the ones the Go tests of the native compaction use (the same
// requests and the same token model; internal/adapter/opencode/compact.go).
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { spawnSync } = require('node:child_process');

const driverPath = path.join(__dirname, '..', 'internal', 'adapter', 'opencode', 'compact_driver.js');
const source = fs.readFileSync(driverPath, 'utf8');

// The driver is self-contained (it runs from `node -e`) and prints exactly one
// result line through its single write.
assert.match(source, /require\('http'\)/, 'the driver uses only built-in modules');
assert.match(source, /spawn\('opencode', \['serve', '--pure', '--hostname', '127\.0\.0\.1', '--port', String\(port\)\],/,
	"the driver starts `opencode serve --pure` on the port it picked");
assert.equal(source.split('process.stdout.write').length - 1, 1, 'the driver writes its result in one place');

const password = 'c1e2a3b4d5e6f7089a0b1c2d3e4f5061728394a5b6c7d8e9f0a1b2c3d4e5f607';
const session = 'ses_compact';

// The fake `opencode`: it records its argv and the requests it answered, and
// serves the session's messages around a summarize call, as the fixtures of
// the Go tests do.
const fake = `'use strict';
const fs = require('fs');
const http = require('http');
const expected = process.env.FAKE_EXPECTED_PASSWORD;
const mode = process.env.FAKE_MODE;
const port = Number(process.argv[process.argv.indexOf('--port') + 1]);
fs.writeFileSync(process.env.FAKE_ARGV_FILE, JSON.stringify(process.argv.slice(1)));
let summarized = false;
const before = [{ info: { role: 'assistant', tokens: { input: 100, output: 10, reasoning: 0, cache: { read: 5, write: 5 } } } }];
const after = [{ info: { role: 'assistant', summary: true, tokens: { input: 0, output: 7, reasoning: 0, cache: { read: 0, write: 0 } } } }];
const record = entry => fs.appendFileSync(process.env.FAKE_LOG_FILE, JSON.stringify(entry) + '\\n');
const server = http.createServer((req, res) => {
  const entry = { method: req.method, url: req.url, auth: Boolean(req.headers.authorization) };
  const wanted = 'Basic ' + Buffer.from('opencode:' + expected).toString('base64');
  const ok = req.headers.authorization === wanted;
  if (req.url === '/app') {
    entry.status = mode === 'open' ? 200 : 401;
    record(entry);
    res.writeHead(entry.status, { 'content-type': 'application/json' });
    res.end(mode === 'open' ? '{}' : '');
    return;
  }
  if (!ok) {
    entry.status = 401;
    record(entry);
    res.writeHead(401);
    res.end();
    return;
  }
  if (req.method === 'GET' && /\\/message$/.test(req.url.split('?')[0]) && mode === 'huge') {
    // A message list past the driver's cap: it must be refused, not truncated.
    entry.status = 200;
    record(entry);
    res.writeHead(200, { 'content-type': 'application/json' });
    res.end('[' + JSON.stringify({ pad: 'x'.repeat(4 * 1024 * 1024 + 16) }) + ']');
    return;
  }
  if (req.method === 'GET' && /\\/message$/.test(req.url.split('?')[0]) && mode === 'badlist') {
    // The token reads fail; the confirmed compaction must still succeed.
    entry.status = 500;
    record(entry);
    res.writeHead(500);
    res.end('boom');
    return;
  }
  if (req.method === 'GET' && /\\/message$/.test(req.url.split('?')[0])) {
    entry.status = 200;
    record(entry);
    res.writeHead(200, { 'content-type': 'application/json' });
    res.end(JSON.stringify(summarized ? after : before));
    return;
  }
  if (req.method === 'POST' && /\\/summarize$/.test(req.url.split('?')[0])) {
    let body = '';
    req.on('data', chunk => { body += chunk; });
    req.on('end', () => {
      entry.body = JSON.parse(body);
      summarized = mode !== 'nosummary';
      entry.status = 200;
      record(entry);
      res.writeHead(200, { 'content-type': 'application/json' });
      res.end(summarized ? 'true' : 'false');
    });
    return;
  }
  entry.status = 404;
  record(entry);
  res.writeHead(404);
  res.end();
});
server.listen(port, '127.0.0.1', () => {
  console.log('opencode server listening on http://127.0.0.1:' + port);
});
`;

const work = fs.mkdtempSync(path.join(fs.realpathSync(os.tmpdir()), 'compact-driver-test-'));
const fakePath = path.join(work, 'fake-opencode.js');
fs.writeFileSync(fakePath, fake);

function run(mode, env) {
	const argvFile = path.join(work, 'argv-' + mode + '.json');
	const logFile = path.join(work, 'log-' + mode + '.json');
	const result = spawnSync(process.execPath, ['-e', source.replace(
		"spawn('opencode', [", () => `spawn(process.execPath, [${JSON.stringify(fakePath)}, `)],
		{
			env: {
				PATH: process.env.PATH, HOME: work, OPENCODE_SERVER_PASSWORD: password,
				AIMEBU_OPENCODE_COMPACT_SESSION: session,
				AIMEBU_OPENCODE_COMPACT_PROVIDER: 'acme',
				AIMEBU_OPENCODE_COMPACT_MODEL: 'big-model',
				AIMEBU_OPENCODE_COMPACT_DIRECTORY: work,
				FAKE_MODE: mode, FAKE_EXPECTED_PASSWORD: mode === 'wrongauth' ? 'another-password-entirely' : password,
				FAKE_ARGV_FILE: argvFile, FAKE_LOG_FILE: logFile, ...env,
			},
			cwd: work, encoding: 'utf8', timeout: 30000,
		});
	const argv = fs.existsSync(argvFile) ? JSON.parse(fs.readFileSync(argvFile, 'utf8')) : null;
	const log = fs.existsSync(logFile)
		? fs.readFileSync(logFile, 'utf8').split('\n').filter(Boolean).map(line => JSON.parse(line))
		: [];
	return { result, argv, log };
}

// oneResult asserts the driver printed exactly one JSON line and never the
// password, on stdout or stderr.
function oneResult(run) {
	const out = run.result.stdout;
	assert.equal(out.split('\n').filter(line => line.trim() !== '').length, 1, 'exactly one output line: ' + JSON.stringify(out));
	const line = JSON.parse(out.trim());
	assert.ok(!out.includes(password), 'the password is not on stdout');
	assert.ok(!run.result.stderr.includes(password), 'the password is not on stderr');
	return line;
}

try {
	const ok = run('ok');
	assert.equal(ok.result.status, 0, 'exit status: ' + ok.result.stderr);
	assert.deepEqual(oneResult(ok), { ok: true, before: 120, after: 7 });
	assert.ok(ok.argv && ok.argv.includes('serve') && ok.argv.includes('--pure'), 'the fake was started as a serve: ' + JSON.stringify(ok.argv));
	assert.ok(!JSON.stringify(ok.argv).includes(password), 'the password is not in the spawned server argv');
	const summarize = ok.log.find(entry => entry.method === 'POST');
	assert.ok(summarize, 'the driver summarized');
	assert.deepEqual(summarize.body, { providerID: 'acme', modelID: 'big-model' });
	assert.equal(new URL('http://x' + summarize.url).searchParams.get('directory'), work, 'the summarize carried the directory');

	const open = run('open');
	assert.equal(open.result.status, 1, 'an unauthenticated server is refused');
	assert.equal(oneResult(open).error, 'auth');
	assert.ok(!open.log.some(entry => entry.method === 'POST'), 'nothing was summarized on an open server');

	const wrong = run('wrongauth');
	assert.equal(wrong.result.status, 1, 'a wrong password fails');
	assert.equal(oneResult(wrong).error, 'messages');
	assert.ok(!wrong.log.some(entry => entry.method === 'POST'), 'nothing was summarized with a wrong password');

	// An oversize list is refused by the response cap, and the token figures
	// fall back to 0; the confirmed compaction is not failed by it.
	const huge = run('huge');
	assert.equal(huge.result.status, 0, 'an oversize message list does not fail a confirmed compaction: ' + huge.result.stderr);
	assert.deepEqual(oneResult(huge), { ok: true, before: 0, after: 0 });
	assert.ok(huge.log.some(entry => entry.method === 'POST'), 'the driver summarized');

	const badList = run('badlist');
	assert.equal(badList.result.status, 0, 'a failed token read does not fail a confirmed compaction: ' + badList.result.stderr);
	assert.deepEqual(oneResult(badList), { ok: true, before: 0, after: 0 });
	assert.ok(badList.log.some(entry => entry.method === 'POST'), 'the driver summarized');

	const noSummary = run('nosummary');
	assert.equal(noSummary.result.status, 1, 'a summarize that is not confirmed fails');
	assert.equal(oneResult(noSummary).error, 'summarize');

	const usage = run('usage', {
		OPENCODE_SERVER_PASSWORD: '', AIMEBU_OPENCODE_COMPACT_SESSION: '',
		AIMEBU_OPENCODE_COMPACT_PROVIDER: '', AIMEBU_OPENCODE_COMPACT_MODEL: '',
	});
	assert.equal(usage.result.status, 1, 'a driver without its environment refuses to run');
	assert.equal(oneResult(usage).error, 'usage');

	console.log('opencode-compact-driver: ok');
} finally {
	fs.rmSync(work, { recursive: true, force: true });
}
