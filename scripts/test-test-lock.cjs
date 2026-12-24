// scripts/test-lock.sh: the shared test lock lets up to N commands hold it at once (N defaults to 3, AIMEBU_TEST_LOCK_SLOTS overrides it),
// first come first served across the slots, shows who holds each slot, and has an --exclusive mode that waits for all N slots. Plain `flock`
// and the script of an older checkout hold the lock file exclusively, so they exclude every slot and every exclusive run, in both directions.
// macOS has no flock(1): there, and wherever AIMEBU_TEST_LOCK_NO_FLOCK=1 forces it, the script takes the same flock(2) locks through
// python3's fcntl, so every case here still proves the same thing. With neither flock nor a working python3 on PATH the script fails fast.
// Every case uses its own lock and queue under a temp directory, never the real /tmp/aimebu-test.lock.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { spawn, spawnSync } = require('node:child_process');

const work = fs.mkdtempSync(path.join(fs.realpathSync(os.tmpdir()), 'test-lock-test-'));
const script = path.join(__dirname, 'test-lock.sh');
const env = { PATH: process.env.PATH, HOME: work, AIMEBU_TEST_LOCK: path.join(work, 'lock'), AIMEBU_TEST_QUEUE: path.join(work, 'queue'),
  AIMEBU_TEST_LOCK_SLOTS: '1', AIMEBU_TEST_LOCK_POLL: '0.1', AIMEBU_TEST_LOCK_REPORT: '60' };
const hasFlock = spawnSync('sh', ['-c', 'command -v flock >/dev/null 2>&1']).status === 0;
const hasFallback = spawnSync('sh', ['-c', 'command -v python3 >/dev/null 2>&1 && python3 -c "import fcntl" >/dev/null 2>&1']).status === 0;
// An exclusive flock(2) holder of FILE that runs CMD ARGS until it is killed: the real flock(1) where it exists, otherwise the same syscall
// through python3's fcntl (the script's macOS fallback) — the kernel lock is the same thing either way, so the holder proves the same exclusion.
const holdExcl = (file, cmd, args, opts = {}) => hasFlock
  ? spawn('flock', [file, cmd, ...args], { env: opts.env || env })
  : spawn('python3', ['-c', 'import fcntl, subprocess, sys\nf = open(sys.argv[1], "ab")\nfcntl.flock(f, fcntl.LOCK_EX)\nr = subprocess.run(sys.argv[2:])\nsys.exit(128 - r.returncode if r.returncode < 0 else r.returncode)',
      file, cmd, ...args], { env: opts.env || env });
const sleep = ms => new Promise(r => setTimeout(r, ms));
const lockRun = (cmd, args = [], opts = {}) => {
  const runEnv = opts.env || env;
  const argv = opts.exclusive ? ['--exclusive', cmd, ...args] : [cmd, ...args];
  const child = spawn('sh', [script, ...argv], { env: runEnv, stdio: ['ignore', 'pipe', 'pipe'] });
  const run = { child, out: '', err: '' };
  child.stdout.on('data', d => { run.out += d; });
  child.stderr.on('data', d => { run.err += d; });
  run.done = new Promise(r => child.on('close', code => r(code)));
  return run;
};
// flockN probes whether anybody holds an exclusive flock(2) on the lock file: through the real flock(1) when it exists, otherwise through
// python3's fcntl, which locks the same kernel object — so the probe proves the same thing on both paths.
const flockN = (lock = env.AIMEBU_TEST_LOCK) => hasFlock
  ? spawnSync('flock', ['-n', lock, 'true'], { env }).status
  : spawnSync('python3', ['-c', 'import fcntl, sys\nf = open(sys.argv[1], "ab")\ntry:\n\tfcntl.flock(f, fcntl.LOCK_EX | fcntl.LOCK_NB)\nexcept OSError:\n\tsys.exit(1)\nsys.exit(0)', lock], { env }).status;
const order = path.join(work, 'order');
// A holder that runs until a release file appears, so no case depends on how fast the machine is.
const until = file => `while [ ! -e ${file} ]; do sleep 0.1; done`;
// Holder commands that may only count as started once all of them hold the lock: each appends its name, then waits until the file names every
// holder, so the names can only all appear when the holders really run side by side.
const together = (names, file) => names.map((name, i) =>
  `echo ${name} >> ${file}; while [ $(( $(wc -l < ${file}) )) -lt ${names.length} ]; do sleep 0.05; done; ${until(file + '.rel' + i)}`);
const waitFor = async (cond, what) => { for (let i = 0; i < 300 && !cond(); i++) await sleep(100); assert.ok(cond(), what); };
const waitLines = run => run.err.split('\n').filter(line => line.startsWith('waiting for the test lock'));
// The wait line is parsed elsewhere (it shows in the UI as "Test queue #N"): its prefix and its `position N` field must keep this shape in
// every mode, plain or exclusive, priority lane or not.
const assertWaitLineFormat = (run, what) => {
  assert.ok(waitLines(run).length >= 1, what);
  waitLines(run).forEach(line => assert.match(line, /^waiting for the test lock \(position \d+, /, 'the wait line keeps the parsed format'));
};
const slotsDir = q => path.join(q, 'slots');
const liveSlots = q => { // an empty answer while the queue does not exist yet: a process that has not started holds no slots
  try { return fs.readdirSync(slotsDir(q)).filter(f => f.endsWith('.slot') && !f.startsWith('.')); } catch { return []; }
};
const waitSlots = async (q, n, what) => { for (let i = 0; i < 300 && liveSlots(q).length < n; i++) await sleep(100); assert.equal(liveSlots(q).length, n, what); };

(async () => {
  // One slot at a time (the old behavior, pinned here with AIMEBU_TEST_LOCK_SLOTS=1): three waiters behind one holder are served in the order
  // they asked, and the waiting ones say who holds the slot and where they stand.
  const holder = lockRun('sh', ['-c', `echo holder-started; ${until(path.join(work, 'rel1'))}`]);
  await waitFor(() => holder.out.includes('holder-started') && liveSlots(env.AIMEBU_TEST_QUEUE).length === 1, 'the holder is running');
  assert.equal(flockN(), 1, 'the script holds the lock while its command runs');
  const meta = fs.readFileSync(path.join(slotsDir(env.AIMEBU_TEST_QUEUE), liveSlots(env.AIMEBU_TEST_QUEUE)[0]), 'utf8');
  assert.match(meta, /^cmd=sh -c echo holder-started; while /m, 'the slot token says who holds it');
  assert.match(meta, /^since=\d{4}-\d\d-\d\dT[\d:]+Z$/m);
  const waiters = [];
  for (const name of ['w1', 'w2', 'w3']) {
    waiters.push(lockRun('sh', ['-c', `echo ${name} >> ${order}; sleep 0.3`]));
    await waitFor(() => waiters[waiters.length - 1].err.includes('waiting for the test lock'), 'the waiter reports');
  }
  fs.writeFileSync(path.join(work, 'rel1'), '');
  const codes = await Promise.all([holder.done, ...waiters.map(w => w.done)]);
  assert.deepEqual(codes, [0, 0, 0, 0]);
  assert.equal(holder.out, 'holder-started\n');
  assert.deepEqual(fs.readFileSync(order, 'utf8').split('\n').filter(Boolean), ['w1', 'w2', 'w3'], 'served in ticket order');
  waiters.forEach((w, i) => {
    assert.match(w.err, new RegExp(`waiting for the test lock \\(position ${i + 1}, held by 1 of 1 slots: sh -c echo holder-started; while .* since \\d{4}-`), `waiter ${i + 1} reports its position and the holder`);
    assertWaitLineFormat(w, `waiter ${i + 1} has wait lines`);
  });
  assert.equal(flockN(), 0, 'the lock is free again');
  assert.equal(liveSlots(env.AIMEBU_TEST_QUEUE).length, 0, 'the slot tokens are gone');
  assert.deepEqual(fs.readdirSync(env.AIMEBU_TEST_QUEUE).filter(f => f.endsWith('.ticket')), [], 'no tickets are left');

  // A steady queue stays quiet; a changed position reports immediately even before the time limit.
  const quietHolder = lockRun('sh', ['-c', `echo quiet-holder-started; ${until(path.join(work, 'rel-quiet-holder'))}`]);
  await waitFor(() => quietHolder.out.includes('quiet-holder-started'), 'the quiet holder is running');
  const first = lockRun('sh', ['-c', `echo first-started; ${until(path.join(work, 'rel-first'))}`]);
  await waitFor(() => first.err.includes('waiting for the test lock'), 'the first waiter reports on arrival');
  const second = lockRun('echo', ['second-ran']);
  await waitFor(() => second.err.includes('waiting for the test lock'), 'the second waiter reports on arrival');
  assert.match(second.err, /position 2, held by 1 of 1 slots: sh -c echo quiet-holder-started/);
  await sleep(2200);
  const quietReports = waitLines(second).length;
  fs.writeFileSync(path.join(work, 'rel-quiet-holder'), '');
  await waitFor(() => first.out.includes('first-started'), 'the first waiter takes the lock');
  await waitFor(() => waitLines(second).some(line => /position 1, held by 1 of 1 slots: sh -c echo first-started/.test(line)), 'the waiter reports its new position immediately');
  const changedReports = waitLines(second).filter(line => /position 1, held by 1 of 1 slots: sh -c echo first-started/.test(line));
  fs.writeFileSync(path.join(work, 'rel-first'), '');
  assert.deepEqual(await Promise.all([quietHolder.done, first.done, second.done]), [0, 0, 0]);
  assert.equal(second.out, 'second-ran\n', 'the second waiter runs after the lock frees');
  assert.equal(quietReports, 1, 'no repeated report while holder and position stay the same');
  assert.equal(changedReports.length, 1, 'the waiter reports its new position immediately');
  assert.doesNotMatch(second.err, /run_command/, 'a short wait is not told about run_command');

  // An inline agent turn command that has to queue is told at once, not after the 600 s default: the wait blocks the whole turn and
  // nothing wakes it when the command ends, and the guidance says to run long tests through run_command. A run_command job carries
  // AIMEBU_RUN_COMMAND=1 and gets no such notice; an inline command that acquires a free slot does not queue and is not told either.
  const ienv = { ...env, AIMEBU_TEST_LOCK: path.join(work, 'ilock'), AIMEBU_TEST_QUEUE: path.join(work, 'iqueue') };
  const inlineHolder = lockRun('sh', ['-c', `echo inline-holder-started; ${until(path.join(work, 'rel-inline'))}`], { env: ienv });
  await waitFor(() => inlineHolder.out.includes('inline-holder-started'), 'the inline-case holder is running');
  const inlineWaiter = lockRun('echo', ['inline-ran'], { env: { ...ienv, AIMEBU_AGENT_KEY: 'aak_inline_test' } });
  await waitFor(() => inlineWaiter.err.includes('waiting for the test lock'), 'the inline waiter reports');
  assert.match(inlineWaiter.err, /running inline inside an agent turn/, 'the inline waiter is told at once');
  assert.match(inlineWaiter.err, /the wait blocks the whole turn, and nothing wakes you when it ends/, 'the notice names the cost');
  assert.match(inlineWaiter.err, /run_command tool/, 'the notice says what to use instead');
  assert.equal(inlineWaiter.err.split('\n').filter(line => /running inline inside an agent turn/.test(line)).length, 1, 'the notice prints once');
  fs.writeFileSync(path.join(work, 'rel-inline'), '');
  assert.equal(await inlineWaiter.done, 0);
  assert.equal(inlineWaiter.out, 'inline-ran\n', 'the inline waiter still runs once the lock frees');

  const menv = { ...env, AIMEBU_TEST_LOCK: path.join(work, 'mlock'), AIMEBU_TEST_QUEUE: path.join(work, 'mqueue') };
  const markerHolder = lockRun('sh', ['-c', `echo marker-holder-started; ${until(path.join(work, 'rel-marker'))}`], { env: menv });
  await waitFor(() => markerHolder.out.includes('marker-holder-started'), 'the marker-case holder is running');
  const markerWaiter = lockRun('echo', ['marker-ran'], { env: { ...menv, AIMEBU_AGENT_KEY: 'aak_inline_test', AIMEBU_RUN_COMMAND: '1' } });
  await waitFor(() => markerWaiter.err.includes('waiting for the test lock'), 'the run_command waiter reports');
  assert.doesNotMatch(markerWaiter.err, /running inline inside an agent turn/, 'a run_command job is not told it is inline');
  fs.writeFileSync(path.join(work, 'rel-marker'), '');
  assert.equal(await markerWaiter.done, 0);
  assert.equal(markerWaiter.out, 'marker-ran\n');

  const fenv = { ...env, AIMEBU_TEST_LOCK: path.join(work, 'flock'), AIMEBU_TEST_QUEUE: path.join(work, 'fqueue') };
  const inlineFree = lockRun('echo', ['inline-free-ran'], { env: { ...fenv, AIMEBU_AGENT_KEY: 'aak_inline_test' } });
  assert.equal(await inlineFree.done, 0);
  assert.equal(inlineFree.out, 'inline-free-ran\n');
  assert.doesNotMatch(inlineFree.err, /running inline inside an agent turn/, 'a free inline slot does not queue and is not told');

  // A waiter past the warn threshold is told once, on stderr, to take long waits through run_command, while the regular wait lines keep
  // their own rhythm; a short threshold set by the environment keeps the case in seconds.
  const wenv = { ...env, AIMEBU_TEST_LOCK: path.join(work, 'wlock'), AIMEBU_TEST_QUEUE: path.join(work, 'wqueue'), AIMEBU_TEST_LOCK_WARN: '1' };
  const warnHolder = lockRun('sh', ['-c', `echo warn-holder-started; ${until(path.join(work, 'rel-warn'))}`], { env: wenv });
  await waitFor(() => warnHolder.out.includes('warn-holder-started'), 'the warn-case holder is running');
  const warner = lockRun('echo', ['warner-ran'], { env: wenv });
  await waitFor(() => warner.err.includes('still waiting for the test lock after 1 s'), 'the long waiter is warned about run_command');
  assert.match(warner.err, /run a long wait through the aimebu run_command tool/, 'the warning says what to do instead');
  await sleep(1500);
  const warnLines = warner.err.split('\n').filter(line => line.startsWith('still waiting for the test lock'));
  assert.equal(warnLines.length, 1, 'the warning prints once, not on every poll');
  assert.match(warner.err, /waiting for the test lock \(position 1, held by 1 of 1 slots: sh -c echo warn-holder-started/, 'the regular wait lines continue');
  assertWaitLineFormat(warner, 'the warned waiter has regular wait lines');
  fs.writeFileSync(path.join(work, 'rel-warn'), '');
  assert.deepEqual(await Promise.all([warnHolder.done, warner.done]), [0, 0]);
  assert.equal(warner.out, 'warner-ran\n', 'the warned waiter still runs once the lock frees');

  // Priority lane: after the holder, a priority caller runs before normal waiters (never before the holder), priority callers keep their own
  // order, normal waiters keep theirs, and an unset variable changes nothing (the cases above). Private lock and queue, as everywhere here.
  const penv = { ...env, AIMEBU_TEST_LOCK: path.join(work, 'plock'), AIMEBU_TEST_QUEUE: path.join(work, 'pqueue') };
  const pHolder = lockRun('sh', ['-c', `echo holder-started; ${until(path.join(work, 'rel-prio'))}`], { env: penv });
  await waitFor(() => pHolder.out.includes('holder-started'), 'the priority-case holder is running');
  const pw = {};
  for (const [name, extra] of [['n1', {}], ['n2', {}], ['p1', { AIMEBU_TEST_LOCK_PRIORITY: '1' }], ['p2', { AIMEBU_TEST_LOCK_PRIORITY: '1' }]]) {
    pw[name] = lockRun('sh', ['-c', `echo ${name} >> ${order}-prio; sleep 0.2`], { env: { ...penv, ...extra } });
    await waitFor(() => pw[name].err.includes('waiting for the test lock'), `${name} reports`);
  }
  assert.match(pw.p1.err, /position 1, priority lane, held by 1 of 1 slots: sh -c echo holder-started/, 'a priority waiter jumps ahead of the normal ones and says so');
  assert.match(pw.p2.err, /position 2, priority lane, held by 1 of 1 slots/);
  await waitFor(() => pw.n1.err.includes('position 3, held by 1 of 1 slots:'), 'normal waiters are pushed back and do not claim the lane');
  assert.doesNotMatch(pw.n1.err, /priority lane/);
  assert.equal(fs.existsSync(`${order}-prio`), false, 'the priority waiter does not preempt the holder');
  fs.writeFileSync(path.join(work, 'rel-prio'), '');
  assert.deepEqual(await Promise.all([pHolder.done, ...Object.values(pw).map(w => w.done)]), [0, 0, 0, 0, 0]);
  assert.deepEqual(fs.readFileSync(`${order}-prio`, 'utf8').split('\n').filter(Boolean), ['p1', 'p2', 'n1', 'n2'], 'priority callers first, each lane in ticket order');

  // The exit status of the command is the script's.
  assert.equal(await lockRun('sh', ['-c', 'exit 7']).done, 7);

  // A ticket nobody holds a lock on is stale and dropped, even if the pid it names is alive here (pid 1): ownership is the flock, which the
  // kernel frees when the owner dies in any PID namespace or container, so no pid is ever looked up.
  const q = env.AIMEBU_TEST_QUEUE;
  fs.writeFileSync(path.join(q, '000000000001.ticket'), 'pid=1\nid=ghost\nsince=2000-01-01T00:00:00Z\ncmd=ghost\n');
  const afterStale = lockRun('echo', ['after-stale']);
  assert.equal(await afterStale.done, 0);
  assert.equal(afterStale.out, 'after-stale\n');
  assert.equal(fs.existsSync(path.join(q, '000000000001.ticket')), false, 'the unlocked ticket is dropped');

  // A ticket whose owner holds its flock is live, even when the pid it names is dead here: that is a waiter from another PID namespace. It is
  // ahead in the queue, so the script waits for it, and goes once the owner (and so its lock) is gone.
  const foreign = path.join(q, '000000000002.ticket');
  fs.writeFileSync(foreign, 'pid=2999999\nid=foreign\nsince=2000-01-01T00:00:00Z\ncmd=other container\n');
  const owner = holdExcl(foreign, 'sh', ['-c', until(path.join(work, 'rel2'))]);
  // The foreign holder is only live once it holds the ticket's flock; a probe that can take the lock means it has not yet.
  await waitFor(() => flockN(foreign) === 1, 'the foreign ticket is flocked');
  const behindForeign = lockRun('echo', ['after-foreign']);
  await waitFor(() => behindForeign.err.includes('waiting for the test lock'), 'the waiter reports');
  await sleep(500);
  assert.equal(behindForeign.out, '', 'a live foreign ticket keeps its place in the queue');
  assert.equal(fs.existsSync(foreign), true);
  assert.match(behindForeign.err, /position 2,/);
  fs.writeFileSync(path.join(work, 'rel2'), '');
  assert.equal(await behindForeign.done, 0);
  assert.equal(behindForeign.out, 'after-foreign\n');
  assert.equal(fs.existsSync(foreign), false, 'the ticket is dropped once its owner is gone');

  // A real second PID namespace, when the sandbox allows one: a holder there is seen as a holder here.
  const ns = spawnSync('unshare', ['--pid', '--fork', '--mount-proc', 'true'], { env });
  if (ns.status === 0) {
    const inNs = spawn('unshare', ['--pid', '--fork', '--mount-proc', 'sh', script, 'sh', '-c', `echo in-ns; ${until(path.join(work, 'rel3'))}`], { env });
    await waitSlots(q, 1, 'the in-ns holder holds the lock');
    const behindNs = lockRun('echo', ['after-ns']);
    await waitFor(() => behindNs.err.includes('waiting for the test lock'), 'the waiter reports');
    assert.equal(behindNs.out, '', 'a holder in another PID namespace is waited for');
    assert.match(behindNs.err, /held by sh -c echo in-ns; while .* since/);
    fs.writeFileSync(path.join(work, 'rel3'), '');
    assert.equal(await behindNs.done, 0);
  } else console.log('test-lock: no PID namespace here, skipped the unshare case');

  // Plain flock on the same lock excludes the script, and the script excludes plain flock: a plain hold is exclusive, so it takes the whole
  // machine. A holder file nobody holds a lock on is dropped, not believed: a plain flock holder is an unknown holder, whatever a stale file says.
  fs.writeFileSync(path.join(q, 'holder'), 'id=old\nsince=2000-01-01T00:00:00Z\ncmd=crashed run\n');
  const plain = holdExcl(env.AIMEBU_TEST_LOCK, 'sh', ['-c', until(path.join(work, 'rel4'))]);
  await waitFor(() => flockN() === 1, 'the plain flock holder holds the lock');
  const behind = lockRun('echo', ['after-plain']);
  await waitFor(() => behind.err.includes('waiting for the test lock'), 'the waiter reports');
  await sleep(500);
  assert.equal(behind.out, '', 'the script waits for a plain flock holder');
  assert.match(behind.err, /held by an unknown holder/);
  assert.doesNotMatch(behind.err, /crashed run/);
  fs.writeFileSync(path.join(work, 'rel4'), '');
  assert.equal(await behind.done, 0);
  assert.equal(behind.out, 'after-plain\n');
  plain.kill();
  assert.equal(spawnSync('sh', [script], { env }).status, 2, 'no command is a usage error');
  assert.equal(spawnSync('sh', [script, '--exclusive', 'true'], { env: { ...env, AIMEBU_TEST_LOCK_SLOTS: 'x' } }).status, 2, 'a bad slot count is a usage error');
  // One leading -- is the end of options, after --exclusive too: the command itself may begin with -, and -- is never run as the command
  // (it is on no PATH, so treating it as the command died with 127). A bare -- with no command stays a usage error.
  assert.equal(spawnSync('sh', [script, '--', 'true'], { env }).status, 0, 'a leading -- is dropped, and the command runs');
  assert.equal(spawnSync('sh', [script, '--exclusive', '--', 'true'], { env }).status, 0, 'a leading -- is accepted after --exclusive too');
  const bareDash = spawnSync('sh', [script, '--'], { env, encoding: 'utf8' });
  assert.equal(bareDash.status, 2, 'a bare -- with no command is a usage error');
  assert.match(bareDash.stderr, /usage: scripts\/test-lock\.sh \[--exclusive\] \[--\] <command>/, 'the bare -- usage error shows the updated synopsis');

  // A slot holder must reject an exclusive child before it can queue behind its own lock.
  const nestedEnv = { ...env, AIMEBU_TEST_LOCK: path.join(work, 'nested-lock'), AIMEBU_TEST_QUEUE: path.join(work, 'nested-queue') };
  const nested = spawnSync('sh', [script, 'sh', script, '--exclusive', 'true'], { env: nestedEnv, encoding: 'utf8', timeout: 3000 });
  assert.equal(nested.error, undefined, 'the nested exclusive attempt ends without timing out');
  assert.equal(nested.status, 2, 'a nested exclusive attempt is a usage error');
  assert.match(nested.stderr, /nested test lock: this command takes the exclusive lock itself \(for example make gate\); run it without scripts\/test-lock\.sh/);

  // A slot holder passes its marker to its children too, and a nested non-exclusive call reuses the slot its parent already holds instead of
  // queueing for a second one: `make test-web` locks around its bundle-ceiling Go test, and a nested call that queued while an exclusive run
  // waited for every slot — one of them the nested call's own parent — deadlocked the queue. The nested call must return while its parent
  // still holds the slot, without a second token or a ticket of its own.
  const slotMarkerEnv = { ...env, AIMEBU_TEST_LOCK: path.join(work, 'slot-marker-lock'), AIMEBU_TEST_QUEUE: path.join(work, 'slot-marker-queue') };
  const exportsSlot = spawnSync('sh', [script, 'sh', '-c', 'printf "%s\\n" "$AIMEBU_TEST_LOCK_HELD"'],
    { env: slotMarkerEnv, encoding: 'utf8', timeout: 3000 });
  assert.equal(exportsSlot.status, 0, 'the slot command completes');
  assert.equal(exportsSlot.stdout, 'slot\n', 'the slot hold exports its marker');
  const slotHolder = lockRun('sh', ['-c', `echo slot-holder-started; ${until(path.join(work, 'rel-slot-nested'))}`]);
  await waitFor(() => slotHolder.out.includes('slot-holder-started') && liveSlots(env.AIMEBU_TEST_QUEUE).length === 1, 'the slot holder is running');
  const slotWaiter = lockRun('echo', ['slot-waiter-ran']);
  await waitFor(() => slotWaiter.err.includes('waiting for the test lock'), 'the ordinary waiter queues behind the slot holder');
  const nestedSlot = spawnSync('sh', [script, 'echo', 'nested-slot-ran'],
    { env: { ...env, AIMEBU_TEST_LOCK_HELD: 'slot' }, encoding: 'utf8', timeout: 5000 });
  assert.equal(nestedSlot.error, undefined, 'the nested slot call returns while its parent still holds the slot, it does not queue');
  assert.equal(nestedSlot.status, 0, 'the nested slot call succeeds');
  assert.equal(nestedSlot.stdout, 'nested-slot-ran\n');
  assert.equal(liveSlots(env.AIMEBU_TEST_QUEUE).length, 1, 'the nested call takes no second slot token');
  assert.equal(fs.readdirSync(env.AIMEBU_TEST_QUEUE).filter(f => f.endsWith('.ticket')).length, 1, 'the nested call takes no ticket of its own');
  fs.writeFileSync(path.join(work, 'rel-slot-nested'), '');
  assert.deepEqual(await Promise.all([slotHolder.done, slotWaiter.done]), [0, 0]);
  assert.equal(slotWaiter.out, 'slot-waiter-ran\n', 'the ordinary waiter still runs after the holder frees the slot');
  // The same reuse, through a real hold: the outer script exports the marker, the inner one sees it and runs without joining the queue.
  const realNested = spawnSync('sh', [script, 'sh', script, 'echo', 'real-nested-ran'], { env: nestedEnv, encoding: 'utf8', timeout: 5000 });
  assert.equal(realNested.error, undefined, 'a nested call inside a real slot holder returns without queueing');
  assert.equal(realNested.status, 0, 'the nested call inside a real slot holder succeeds');
  assert.equal(realNested.stdout, 'real-nested-ran\n');

  // An exclusive holder passes its marker to children. Either kind of nested
  // request reuses that hold without creating a second lock or queue.
  const exclusiveEnv = { ...env, AIMEBU_TEST_LOCK: path.join(work, 'exclusive-lock'), AIMEBU_TEST_QUEUE: path.join(work, 'exclusive-queue') };
  const exportsExclusive = spawnSync('sh', [script, '--exclusive', 'sh', '-c', 'printf "%s\\n" "$AIMEBU_TEST_LOCK_HELD"'],
    { env: exclusiveEnv, encoding: 'utf8', timeout: 3000 });
  assert.equal(exportsExclusive.status, 0, 'the exclusive command completes');
  assert.equal(exportsExclusive.stdout, 'exclusive\n', 'the exclusive hold exports its marker');
  for (const mode of [[], ['--exclusive']]) {
    const bypassEnv = { ...env, AIMEBU_TEST_LOCK_HELD: 'exclusive',
      AIMEBU_TEST_LOCK: path.join(work, `bypass-${mode.length}-lock`),
      AIMEBU_TEST_QUEUE: path.join(work, `bypass-${mode.length}-queue`) };
    const bypass = spawnSync('sh', [script, ...mode, 'echo', 'nested-ran'],
      { env: bypassEnv, encoding: 'utf8', timeout: 3000 });
    assert.equal(bypass.status, 0, 'a nested request completes');
    assert.equal(bypass.stdout, 'nested-ran\n');
    assert.equal(fs.existsSync(bypassEnv.AIMEBU_TEST_LOCK), false, 'a nested request does not take a lock');
    assert.equal(fs.existsSync(bypassEnv.AIMEBU_TEST_QUEUE), false, 'a nested request does not join a queue');
  }

  // macOS has no flock(1): with AIMEBU_TEST_LOCK_NO_FLOCK=1 (test-only, like AIMEBU_TEST_LOCK_NOW) the script locks through python3's fcntl.flock (flock(2))
  // instead, and everything else behaves the same — the wait lines and positions, the ticket order across the slots, the slot count, and the
  // exclusion of a plain flock(2) holder, which is the same kernel lock the probe takes. Skipped where python3 is missing (the flock path is the
  // only mechanism there, as in the web-test container).
  if (hasFallback) {
    const fenv = { ...env, AIMEBU_TEST_LOCK: path.join(work, 'nflock-lock'), AIMEBU_TEST_QUEUE: path.join(work, 'nflock-queue'), AIMEBU_TEST_LOCK_NO_FLOCK: '1' };
    const nfHolder = lockRun('sh', ['-c', `echo nf-holder-started; ${until(path.join(work, 'rel-nf'))}`], { env: fenv });
    await waitFor(() => nfHolder.out.includes('nf-holder-started'), 'the fallback holder is running');
    assert.equal(flockN(fenv.AIMEBU_TEST_LOCK), 1, 'the fallback hold excludes a plain flock(2) probe');
    const nfWaiters = [];
    for (const name of ['n1', 'n2', 'n3']) {
      nfWaiters.push(lockRun('sh', ['-c', `echo ${name} >> ${order}-nf; sleep 0.2`], { env: fenv }));
      await waitFor(() => nfWaiters[nfWaiters.length - 1].err.includes('waiting for the test lock'), `${name} reports`);
    }
    assert.match(nfWaiters[2].err, /position 3, held by 1 of 1 slots:/, 'the fallback queue reports positions like the flock path');
    fs.writeFileSync(path.join(work, 'rel-nf'), '');
    assert.deepEqual(await Promise.all([nfHolder.done, ...nfWaiters.map(w => w.done)]), [0, 0, 0, 0]);
    assert.deepEqual(fs.readFileSync(`${order}-nf`, 'utf8').split('\n').filter(Boolean), ['n1', 'n2', 'n3'], 'served in ticket order under the fallback');
    // The slot count holds under the fallback too: two holders at once here, a third queues behind both.
    const f2env = { ...fenv, AIMEBU_TEST_LOCK: path.join(work, 'nflock2-lock'), AIMEBU_TEST_QUEUE: path.join(work, 'nflock2-queue'), AIMEBU_TEST_LOCK_SLOTS: '2' };
    const two = together(['b1', 'b2'], path.join(work, 'started-nf')).map(cmd => lockRun('sh', ['-c', cmd], { env: f2env }));
    await waitFor(() => fs.existsSync(path.join(work, 'started-nf')) && fs.readFileSync(path.join(work, 'started-nf'), 'utf8').split('\n').filter(Boolean).length === 2, 'two fallback holders run at once');
    const third = lockRun('echo', ['third-ran'], { env: f2env });
    await waitFor(() => third.err.includes('waiting for the test lock'), 'the third reports');
    assert.match(third.err, /position 1, held by 2 of 2 slots:/);
    for (let i = 0; i < 2; i++) fs.writeFileSync(path.join(work, 'started-nf.rel' + i), '');
    assert.deepEqual(await Promise.all([...two.map(t => t.done), third.done]), [0, 0, 0]);
    assert.equal(third.out, 'third-ran\n');
    // The fallback path parses its arguments before it diverges, and it drops one leading -- exactly like the flock path.
    const nfDash = spawnSync('sh', [script, '--', 'true'], { env: { ...fenv, AIMEBU_TEST_LOCK: path.join(work, 'nflock-dash-lock'), AIMEBU_TEST_QUEUE: path.join(work, 'nflock-dash-queue') } });
    assert.equal(nfDash.status, 0, 'the fallback path drops a leading -- too');
  } else console.log('test-lock: no working python3 here, skipped the no-flock fallback cases');

  // With neither flock nor a working python3 on PATH the script fails fast, before it creates anything, instead of looping forever on
  // "flock: command not found": the message says what to install. On macOS without the command line tools the last command line tools can
  // never exist, and no bare 'flock: command not found' line is printed.
  const ffq = path.join(work, 'never-queue');
  const nowhere = spawnSync('/bin/sh', [script, 'true'], { env: { ...env, PATH: '/nonexistent', AIMEBU_TEST_QUEUE: ffq }, encoding: 'utf8' });
  assert.equal(nowhere.status, 2, 'no lock mechanism is a usage error');
  assert.match(nowhere.stderr, /no lock mechanism: neither flock\(1\) nor a working python3 is on PATH/, 'the failure names what is missing');
  assert.match(nowhere.stderr, /xcode-select --install|brew install flock/, 'the failure says how to install a mechanism');
  assert.doesNotMatch(nowhere.stderr, /flock: command not found/, 'the old looping failure never appears');
  assert.equal(fs.existsSync(ffq), false, 'the failure happens before the queue is created');

  // macOS's /usr/bin/python3 is a shim that may sit on a Command Line Tools install dialog instead of running: a python3 on PATH that never
  // answers must be detected as no python3 within the probe bound, not hung on. A fake on the PATH that sleeps forever proves the probe is bounded.
  // NO_FLOCK=1 forces the fallback branch, which macOS enters anyway because it has no flock(1); without it Linux would use its real flock
  // and never probe python3. AIMEBU_TEST_LOCK_PROBE_SECONDS=5 keeps the case fast: with the default 30 the hang would be cut off only at the
  // bound itself (the slow-but-working case below proves the default is patient enough).
  if (hasFallback) {
    const sleepBin = path.join(work, 'sleepbin');
    fs.mkdirSync(sleepBin);
    fs.writeFileSync(path.join(sleepBin, 'python3'), '#!/bin/sh\nsleep 60\n');
    fs.chmodSync(path.join(sleepBin, 'python3'), 0o755);
    const hangQ = path.join(work, 'hang-queue');
    const hangStart = Date.now();
    const hang = spawnSync('/bin/sh', [script, 'true'], { env: { ...env, PATH: `${sleepBin}:${env.PATH}`, AIMEBU_TEST_QUEUE: hangQ, AIMEBU_TEST_LOCK_NO_FLOCK: '1', AIMEBU_TEST_LOCK_PROBE_SECONDS: '5' }, encoding: 'utf8', timeout: 30000 });
    assert.equal(hang.error, undefined, 'a hung python3 shim does not hang the lock script');
    assert.equal(hang.status, 2, 'a hung python3 is counted as no python3');
    assert.match(hang.stderr, /no lock mechanism: neither flock\(1\) nor a working python3 is on PATH/, 'a hung shim takes the fail-fast path');
    assert.ok(Date.now() - hangStart < 20000, `the hung shim is detected within seconds, took ${Date.now() - hangStart} ms`);
    assert.equal(fs.existsSync(hangQ), false, 'nothing is created when the probe hangs');

    // A python3 that runs but has no fcntl (a stripped or alternate interpreter) is also no python3.
    const nofcntlBin = path.join(work, 'nofcntlbin');
    fs.mkdirSync(nofcntlBin);
    fs.writeFileSync(path.join(nofcntlBin, 'python3'), '#!/bin/sh\nexit 0\n');
    fs.chmodSync(path.join(nofcntlBin, 'python3'), 0o755);
    const nofQ = path.join(work, 'nofcntl-queue');
    const nof = spawnSync('/bin/sh', [script, 'true'], { env: { ...env, PATH: `${nofcntlBin}:${env.PATH}`, AIMEBU_TEST_QUEUE: nofQ, AIMEBU_TEST_LOCK_NO_FLOCK: '1' }, encoding: 'utf8', timeout: 30000 });
    assert.equal(nof.status, 2, 'a python3 without fcntl is counted as no python3');
    assert.match(nof.stderr, /no lock mechanism: neither flock\(1\) nor a working python3 is on PATH/, 'the fcntl-less interpreter takes the fail-fast path');
    assert.equal(fs.existsSync(nofQ), false, 'nothing is created when fcntl is missing');

    // Without timeout and gtimeout (macOS has neither) the probe bounds python3 with a background watchdog. That watchdog must not keep the
    // caller's stdout and stderr open: a caller that reads the script's output through a pipe (CI, run_command) waits for every holder of the
    // pipe, so an orphaned `sleep 5` would delay the end of every fallback call by up to five seconds.
    const bare = path.join(work, 'nobounds');
    fs.mkdirSync(bare);
    for (const dir of ['/usr/bin', '/bin', '/usr/local/bin']) {
      for (const name of fs.existsSync(dir) ? fs.readdirSync(dir) : []) {
        if (name === 'timeout' || name === 'gtimeout' || fs.existsSync(path.join(bare, name))) continue;
        try { fs.symlinkSync(path.join(dir, name), path.join(bare, name)); } catch {}
      }
    }
    const promptStart = Date.now();
    const prompt = spawnSync('/bin/sh', [script, 'echo', 'prompt-ran'], { env: { ...env, PATH: bare, AIMEBU_TEST_LOCK: path.join(work, 'prompt-lock'), AIMEBU_TEST_QUEUE: path.join(work, 'prompt-queue'), AIMEBU_TEST_LOCK_NO_FLOCK: '1' }, encoding: 'utf8', timeout: 30000 });
    const promptMs = Date.now() - promptStart;
    assert.equal(prompt.status, 0, `the fallback call with no timeout command succeeds: ${prompt.stderr}`);
    assert.equal(prompt.stdout, 'prompt-ran\n');
    assert.ok(promptMs < 2000, `a fallback call returns promptly through a pipe, took ${promptMs} ms (an orphaned watchdog sleep holds the pipe)`);

    // A slow but working python3 must be accepted: macOS's /usr/bin/python3 shim can take longer on its first start than the 5 s the probe once
    // hard-coded (CI run 49091093885), and a working interpreter behind that start must still lock. The stand-in sleeps past the old bound only
    // for the probe invocation (the probe's command names the .test-lock-probe proof file) and then answers like the real interpreter, so the
    // later flock calls stay fast. With no AIMEBU_TEST_LOCK_PROBE_SECONDS the default 30 s bound accepts an 8 s probe; the same run is red on
    // the 5 s bound of the commit before the variable existed.
    const slowBin = path.join(work, 'slowbin');
    fs.mkdirSync(slowBin);
    const realPython = spawnSync('/bin/sh', ['-c', 'command -v python3'], { encoding: 'utf8' }).stdout.trim();
    const slowShim = '#!/bin/sh\ncase "$*" in *.test-lock-probe.*) sleep "$SLOWPY_SLEEP";; esac\nexec ' + realPython + ' "$@"\n';
    fs.writeFileSync(path.join(slowBin, 'python3'), slowShim);
    fs.chmodSync(path.join(slowBin, 'python3'), 0o755);
    const slowPath = `${slowBin}:${env.PATH}`;
    const slow = spawnSync('/bin/sh', [script, 'echo', 'slow-ran'], { env: { ...env, PATH: slowPath, SLOWPY_SLEEP: '8', AIMEBU_TEST_LOCK: path.join(work, 'slow-lock'), AIMEBU_TEST_QUEUE: path.join(work, 'slow-queue'), AIMEBU_TEST_LOCK_NO_FLOCK: '1' }, encoding: 'utf8', timeout: 60000 });
    assert.equal(slow.status, 0, `a slow but working python3 is accepted: ${slow.stderr}`);
    assert.equal(slow.stdout, 'slow-ran\n', 'the command runs once the slow probe finally answers');

    // A small AIMEBU_TEST_LOCK_PROBE_SECONDS still bounds the probe: a python3 that sleeps past it fails fast with the same message, within the
    // bound plus a margin.
    const tinyStart = Date.now();
    const tiny = spawnSync('/bin/sh', [script, 'true'], { env: { ...env, PATH: slowPath, SLOWPY_SLEEP: '4', AIMEBU_TEST_LOCK_PROBE_SECONDS: '2', AIMEBU_TEST_LOCK: path.join(work, 'tiny-lock'), AIMEBU_TEST_QUEUE: path.join(work, 'tiny-queue'), AIMEBU_TEST_LOCK_NO_FLOCK: '1' }, encoding: 'utf8', timeout: 30000 });
    assert.equal(tiny.status, 2, 'a probe past AIMEBU_TEST_LOCK_PROBE_SECONDS is no lock mechanism');
    assert.match(tiny.stderr, /no lock mechanism: neither flock\(1\) nor a working python3 is on PATH/, 'the small bound takes the fail-fast path');
    assert.ok(Date.now() - tinyStart < 15000, `the small bound fails fast, took ${Date.now() - tinyStart} ms`);
    assert.equal(fs.existsSync(path.join(work, 'tiny-queue')), false, 'nothing is created when the probe is cut off');

    // A value that is not a positive whole number (non-numeric, zero) falls back to the 30 s default, so a typo can only make the probe more
    // patient, never unbounded or instantly fatal: an 8 s probe is accepted under both.
    for (const bad of ['banana', '0']) {
      const fb = spawnSync('/bin/sh', [script, 'echo', 'fb-ran'], { env: { ...env, PATH: slowPath, SLOWPY_SLEEP: '8', AIMEBU_TEST_LOCK_PROBE_SECONDS: bad, AIMEBU_TEST_LOCK: path.join(work, `fb-${bad}-lock`), AIMEBU_TEST_QUEUE: path.join(work, `fb-${bad}-queue`), AIMEBU_TEST_LOCK_NO_FLOCK: '1' }, encoding: 'utf8', timeout: 60000 });
      assert.equal(fb.status, 0, `AIMEBU_TEST_LOCK_PROBE_SECONDS=${bad} falls back to the 30 s default: ${fb.stderr}`);
      assert.equal(fb.stdout, 'fb-ran\n');
    }
  }

  // Three slots are the default: three commands hold the lock at once, a fourth queues behind all of them and says so.
  const denv = { ...env, AIMEBU_TEST_LOCK: path.join(work, 'dlock'), AIMEBU_TEST_QUEUE: path.join(work, 'dqueue') };
  delete denv.AIMEBU_TEST_LOCK_SLOTS;
  const dq = denv.AIMEBU_TEST_QUEUE;
  const three = together(['h1', 'h2', 'h3'], path.join(work, 'started')).map(cmd => lockRun('sh', ['-c', cmd], { env: denv }));
  await waitFor(() => fs.existsSync(path.join(work, 'started')) && fs.readFileSync(path.join(work, 'started'), 'utf8').split('\n').filter(Boolean).length === 3, 'three commands hold the lock at once');
  assert.equal(liveSlots(dq).length, 3, 'three slot tokens are live');
  assert.equal(flockN(denv.AIMEBU_TEST_LOCK), 1, 'a plain exclusive flock is shut out while the slots are held');
  const fourth = lockRun('echo', ['fourth-ran'], { env: denv });
  await waitFor(() => fourth.err.includes('waiting for the test lock'), 'the fourth reports');
  assert.equal(fourth.out, '', 'the fourth waits');
  assert.match(fourth.err, /position 1, held by 3 of 3 slots: sh -c echo h[123] >> .*/);
  for (let i = 0; i < 3; i++) fs.writeFileSync(path.join(work, 'started.rel' + i), '');
  assert.deepEqual(await Promise.all([...three.map(t => t.done), fourth.done]), [0, 0, 0, 0]);
  assert.equal(fourth.out, 'fourth-ran\n', 'the fourth runs once a slot frees');
  assert.equal(liveSlots(dq).length, 0, 'no slot tokens are left');

  // AIMEBU_TEST_LOCK_SLOTS=2 caps the holders at two.
  const s2env = { ...env, AIMEBU_TEST_LOCK: path.join(work, 's2lock'), AIMEBU_TEST_QUEUE: path.join(work, 's2queue'), AIMEBU_TEST_LOCK_SLOTS: '2' };
  const two = together(['a1', 'a2'], path.join(work, 'started2')).map(cmd => lockRun('sh', ['-c', cmd], { env: s2env }));
  await waitFor(() => fs.existsSync(path.join(work, 'started2')) && fs.readFileSync(path.join(work, 'started2'), 'utf8').split('\n').filter(Boolean).length === 2, 'two commands hold the lock at once');
  const third = lockRun('echo', ['third-ran'], { env: s2env });
  await waitFor(() => third.err.includes('waiting for the test lock'), 'the third reports');
  assert.equal(third.out, '', 'the third waits');
  assert.match(third.err, /position 1, held by 2 of 2 slots: sh -c echo a[12] >> .*/);
  for (let i = 0; i < 2; i++) fs.writeFileSync(path.join(work, 'started2.rel' + i), '');
  assert.deepEqual(await Promise.all([...two.map(t => t.done), third.done]), [0, 0, 0]);
  assert.equal(third.out, 'third-ran\n');

  // The queue stays first come first served across the slots: with all three slots busy, five waiters queue up, and they run in ticket order
  // as the slots free, one slot per ticket.
  const senv = { ...env, AIMEBU_TEST_LOCK: path.join(work, 'slock'), AIMEBU_TEST_QUEUE: path.join(work, 'squeue'), AIMEBU_TEST_LOCK_SLOTS: '3' };
  const sq = senv.AIMEBU_TEST_QUEUE;
  const hs = ['h1', 'h2', 'h3'].map((_, i) => lockRun('sh', ['-c', until(path.join(work, 'relh' + i))], { env: senv }));
  await waitSlots(sq, 3, 'the three holders are running');
  const ws = [];
  for (const name of ['w1', 'w2', 'w3', 'w4', 'w5']) {
    ws.push(lockRun('sh', ['-c', `echo ${name} >> ${order}-slots; sleep 0.2`], { env: senv }));
    await waitFor(() => ws[ws.length - 1].err.includes('waiting for the test lock'), `${name} reports`);
  }
  assert.match(ws[3].err, /position 4, held by 3 of 3 slots:/, 'the fourth waiter stands behind the three queued ones');
  for (let i = 0; i < 3; i++) {
    fs.writeFileSync(path.join(work, 'relh' + i), '');
    await waitFor(() => (fs.existsSync(`${order}-slots`) && fs.readFileSync(`${order}-slots`, 'utf8').split('\n').filter(Boolean).length > i), `w${i + 1} takes the freed slot`);
  }
  assert.deepEqual(await Promise.all([...hs.map(h => h.done), ...ws.map(w => w.done)]), Array(8).fill(0));
  assert.deepEqual(fs.readFileSync(`${order}-slots`, 'utf8').split('\n').filter(Boolean), ['w1', 'w2', 'w3', 'w4', 'w5'], 'served in ticket order across the slots');
  assert.equal(liveSlots(sq).length, 0);

  // --exclusive waits until it can hold every slot: it reports the slot holders while they run, runs only when the last one is done, keeps a
  // slot waiter behind itself waiting, and while it runs it shuts out both a plain flock and the slot waiters.
  const rels = ['rele1', 'rele2', 'rele3'].map(f => path.join(work, f));
  const eh = rels.map((_, i) => lockRun('sh', ['-c', until(rels[i])], { env: senv }));
  await waitSlots(sq, 3, 'the exclusive-case holders are running');
  const ex = lockRun('sh', ['-c', `echo ex-ran; ${until(path.join(work, 'rel-ex'))}`], { env: senv, exclusive: true });
  await waitFor(() => ex.err.includes('waiting for the test lock'), 'the exclusive run reports');
  assert.match(ex.err, /position 1, exclusive, held by 3 of 3 slots:/, 'the exclusive run names the slot holders');
  assertWaitLineFormat(ex, 'the exclusive run has wait lines');
  assert.equal(ex.out, '', 'the exclusive run waits for all three slots');
  fs.writeFileSync(rels[0], '');
  await waitFor(() => /held by 2 of 3 slots:/.test(ex.err), 'the exclusive run reports the freed slot');
  fs.writeFileSync(rels[1], '');
  await waitFor(() => /held by 1 of 3 slots:/.test(ex.err), 'and the next one');
  const sw = lockRun('echo', ['sw-ran'], { env: senv });
  await waitFor(() => sw.err.includes('waiting for the test lock'), 'the slot waiter behind the exclusive run reports');
  fs.writeFileSync(rels[2], '');
  await waitFor(() => ex.out.includes('ex-ran'), 'the exclusive run starts only when every slot is free');
  assert.deepEqual(await Promise.all([...eh.map(h => h.done)]), [0, 0, 0]);
  assert.equal(flockN(senv.AIMEBU_TEST_LOCK), 1, 'a plain exclusive flock is shut out while the exclusive run holds the lock');
  assert.equal(sw.out, '', 'the slot waiter stays behind the exclusive run');
  await waitFor(() => /held by sh -c echo ex-ran; while .* since /.test(sw.err), 'the slot waiter is told who holds the lock exclusively');
  fs.writeFileSync(path.join(work, 'rel-ex'), '');
  assert.equal(await ex.done, 0);
  await waitFor(() => sw.out === 'sw-ran\n', 'the slot waiter runs after the exclusive run');
  assert.equal(await sw.done, 0);

  // A slot token nobody holds a flock on is stale and dropped, like a stale ticket: a holder that died frees its slot.
  const q1env = { ...env, AIMEBU_TEST_LOCK: path.join(work, 'q1lock'), AIMEBU_TEST_QUEUE: path.join(work, 'q1queue') };
  fs.mkdirSync(slotsDir(q1env.AIMEBU_TEST_QUEUE), { recursive: true });
  fs.writeFileSync(path.join(slotsDir(q1env.AIMEBU_TEST_QUEUE), '000000000001.slot'), 'id=ghost\nsince=2000-01-01T00:00:00Z\ncmd=ghost\n');
  const afterStaleSlot = lockRun('echo', ['after-stale-slot'], { env: q1env });
  assert.equal(await afterStaleSlot.done, 0);
  assert.equal(afterStaleSlot.out, 'after-stale-slot\n');
  assert.equal(fs.existsSync(path.join(slotsDir(q1env.AIMEBU_TEST_QUEUE), '000000000001.slot')), false, 'the unlocked slot token is dropped');

  // A priority ticket that cuts ahead of a waiter which already holds the shared lock but no slot yet makes that waiter give the shared lock
  // back, so the next free slot goes to the ticket the queue owes it to, not to whoever was holding the lock at the time.
  const cutHolder = lockRun('sh', ['-c', `echo cut-holder-started; ${until(path.join(work, 'rel-cut'))}`]);
  await waitFor(() => cutHolder.out.includes('cut-holder-started'), 'the cut-case holder is running');
  const cutW = lockRun('sh', ['-c', `echo cutw >> ${order}-cut; sleep 0.2`]);
  await waitFor(() => cutW.err.includes('waiting for the test lock'), 'the cut waiter reports');
  const cutP = lockRun('sh', ['-c', `echo cutp >> ${order}-cut; sleep 0.2`], { env: { ...env, AIMEBU_TEST_LOCK_PRIORITY: '1' } });
  await waitFor(() => cutP.err.includes('waiting for the test lock'), 'the priority cutter reports');
  fs.writeFileSync(path.join(work, 'rel-cut'), '');
  assert.deepEqual(await Promise.all([cutHolder.done, cutW.done, cutP.done]), [0, 0, 0]);
  assert.deepEqual(fs.readFileSync(`${order}-cut`, 'utf8').split('\n').filter(Boolean), ['cutp', 'cutw'], 'the priority cutter is served first');

  // The gate holds the lock once, exclusively, and its two lanes run side by side inside that hold: a scratch Makefile shows both lanes seeing the
  // AIMEBU_TEST_LOCK_HELD marker (so the test-ui recipe skips its own lock and cannot hang on the outer hold), a plain flock is shut out while
  // the hold lasts, and the gate, started without the marker, finishes green — which also proves the lanes did not take a second exclusive
  // flock on the lock their hold already owns.
  if (spawnSync('make', ['--version']).status === 0) {
    fs.mkdirSync(path.join(work, 'scripts'));
    fs.copyFileSync(script, path.join(work, 'scripts', 'test-lock.sh'));
    const makesLog = path.join(work, 'makes.log');
    const releaseGate = path.join(work, 'release-gate');
    // The web-test container mounts /tmp without execute permission; use the installed make with a scratch Makefile rather than a script there.
    fs.writeFileSync(path.join(work, 'Makefile'), `.PHONY: test-full test-ui\ntest-full test-ui:\n\t@echo "make $@ held=$\${AIMEBU_TEST_LOCK_HELD:-unset}" >> ${makesLog}\n\t@while [ ! -f ${releaseGate} ]; do sleep 0.05; done\n`);
    const genv = { ...env, AIMEBU_TEST_LOCK: path.join(work, 'glock'), AIMEBU_TEST_QUEUE: path.join(work, 'gqueue') };
    const gateDone = new Promise(resolve => {
      const gate = spawn('sh', [path.join(__dirname, 'gate.sh')], { env: genv, cwd: work, stdio: ['ignore', 'pipe', 'pipe'] });
      let out = '';
      gate.stdout.on('data', d => { out += d; });
      gate.stderr.on('data', d => { out += d; });
      gate.on('close', code => resolve({ code, out }));
    });
    await waitFor(() => fs.existsSync(makesLog) && flockN(genv.AIMEBU_TEST_LOCK) === 1, 'the gate starts and takes the exclusive lock');
    assert.equal(flockN(genv.AIMEBU_TEST_LOCK), 1, 'the gate holds the lock exclusively while its lanes run');
    fs.writeFileSync(releaseGate, '');
    const { code: gateCode, out: gateOut } = await gateDone;
    assert.equal(gateCode, 0, 'the gate is green with the scratch Makefile');
    const makes = fs.readFileSync(makesLog, 'utf8').split('\n').filter(Boolean);
    assert.equal(makes.length, 3, 'the scratch Makefile ran once for the full lane and GATE_UI_RUNS times for the ui lane');
    assert.deepEqual(makes.filter(l => l.includes('test-full')), ['make test-full held=exclusive'], 'the full lane sees the marker');
    assert.deepEqual(makes.filter(l => l.includes('test-ui')), ['make test-ui held=exclusive', 'make test-ui held=exclusive'], 'both ui runs see the marker and skip their own lock');
    assert.match(gateOut, /---- gate: exit 0/, 'the gate reports both lanes green');
  }

  // A standalone make test-ui takes the exclusive lock itself, and a marked one takes no lock at all (where make exists; the Docker web tests
  // have none, like the git case below). A stub node keeps the recipe running long enough to probe the lock from outside.
  if (spawnSync('make', ['--version']).status === 0) {
    const nbin = path.join(work, 'nbin');
    fs.mkdirSync(nbin);
    fs.writeFileSync(path.join(nbin, 'node'), '#!/bin/sh\nsleep 1\nexit 0\n');
    fs.chmodSync(path.join(nbin, 'node'), 0o755);
    const uenv = { ...env, PATH: `${nbin}:${env.PATH}`, AIMEBU_TEST_LOCK: path.join(work, 'ulock'), AIMEBU_TEST_QUEUE: path.join(work, 'uqueue') };
    const plain = spawn('make', ['test-ui'], { env: uenv, cwd: path.join(__dirname, '..'), stdio: 'ignore' });
    await waitFor(() => flockN(uenv.AIMEBU_TEST_LOCK) === 1, 'a standalone make test-ui holds the exclusive lock while it runs');
    await new Promise(r => plain.on('close', r));
    assert.equal(flockN(uenv.AIMEBU_TEST_LOCK), 0, 'and the lock is free again after it');
    const marked = spawn('make', ['test-ui'], { env: { ...uenv, AIMEBU_TEST_LOCK_HELD: 'exclusive' }, cwd: path.join(__dirname, '..'), stdio: 'ignore' });
    // The marked recipe takes no lock: probe for as long as the stub node keeps it alive, so a wrongly taken hold would be seen.
    const markedDone = new Promise(resolve => marked.on('close', resolve));
    let markedClosed = false;
    markedDone.then(() => { markedClosed = true; });
    for (let i = 0; i < 40 && !markedClosed; i++) {
      await sleep(50);
      assert.equal(flockN(uenv.AIMEBU_TEST_LOCK), 0, 'a marked make test-ui takes no lock of its own');
    }
    await markedDone;
  } else console.log('test-lock: no make here, skipped the make test-ui cases');

  // The script of an older checkout holds the lock file exclusively, so it excludes every slot and is waited for like any exclusive holder.
  // The old script is the newest version of test-lock.sh that has no --exclusive (the rewrite sits on top of it); where there is no git (the
  // Docker web tests), the plain-flock cases above already cover the same hold, so the case is skipped there.
  const repo = path.join(__dirname, '..');
  const gitShow = rev => spawnSync('git', ['show', `${rev}:scripts/test-lock.sh`], { cwd: repo });
  let oldShow = null;
  if (gitShow('HEAD').status === 0) {
    for (let rev = 'HEAD'; ;) {
      const parent = spawnSync('git', ['rev-parse', `${rev}^`], { cwd: repo });
      if (parent.status !== 0) break;
      rev = parent.stdout.toString().trim();
      oldShow = gitShow(rev);
      if (oldShow.status !== 0 || !oldShow.stdout.toString().includes('--exclusive')) break;
      oldShow = null;
    }
  }
  if (oldShow && oldShow.status === 0) {
    if (!hasFlock) console.log('test-lock: no flock here, skipped the old-script case (the old checkout itself needs the flock binary)');
    else {
    const oldScript = path.join(work, 'old-test-lock.sh');
    fs.writeFileSync(oldScript, oldShow.stdout);
    const oldHolder = spawn('sh', [oldScript, 'sh', '-c', until(path.join(work, 'rel-old'))], { env });
    const oldHolderDone = new Promise(r => oldHolder.on('close', r));
    await waitFor(() => fs.existsSync(path.join(q, 'holder')), 'the old script holds the lock and published its metadata');
    const afterOld = lockRun('echo', ['after-old']);
    await waitFor(() => afterOld.err.includes('waiting for the test lock'), 'the waiter reports');
    await sleep(400);
    assert.equal(afterOld.out, '', 'the script waits for the old script');
    assert.match(afterOld.err, /held by sh -c while \[ ! -e .* since /, 'the old holder is named, not an unknown one');
    assert.doesNotMatch(afterOld.err, /unknown holder/);
    fs.writeFileSync(path.join(work, 'rel-old'), '');
    assert.equal(await afterOld.done, 0);
    assert.equal(afterOld.out, 'after-old\n');
    assert.equal(await oldHolderDone, 0);
    // And the other way round: a slot holder shuts the old script out until the slot frees.
    const newHolder = lockRun('sh', ['-c', until(path.join(work, 'rel-new'))]);
    await waitSlots(q, 1, 'the new holder is running');
    let oldOut = '';
    const oldWaiter = spawn('sh', [oldScript, 'echo', 'old-ran'], { env });
    oldWaiter.stdout.on('data', d => { oldOut += d; });
    const oldWaiterDone = new Promise(r => oldWaiter.on('close', r));
    await sleep(600);
    assert.equal(oldOut, '', 'the old script waits for a slot holder');
    fs.writeFileSync(path.join(work, 'rel-new'), '');
    await waitFor(() => oldOut === 'old-ran\n', 'the old script runs once the slot frees');
    assert.equal(await oldWaiterDone, 0);
    assert.equal(await newHolder.done, 0);
    }
  } else console.log('test-lock: no git here, skipped the old-script case');

  // Quiet hours: AIMEBU_TEST_LOCK_QUIET=22:00-09:00, with the injected clock AIMEBU_TEST_LOCK_NOW (a file this test moves, since an env
  // value cannot change under a running waiter). Outside the window nothing changes: both slots here run side by side, the child sees no
  // cap, and nothing mentions quiet hours. The window crosses midnight, so 01:00 is inside it: one slot at a time, the second holder
  // queues behind "1 of 1 slots", the running child is capped (GOMAXPROCS=2, -p=2 through GOFLAGS) and told why on stderr.
  const qenv = { ...env, AIMEBU_TEST_LOCK: path.join(work, 'qlock'), AIMEBU_TEST_QUEUE: path.join(work, 'qqueue'),
    AIMEBU_TEST_LOCK_SLOTS: '2', AIMEBU_TEST_LOCK_QUIET: '22:00-09:00', AIMEBU_TEST_LOCK_NOW: path.join(work, 'qclock') };
  const setClock = t => fs.writeFileSync(path.join(work, 'qclock'), t + '\n');
  setClock('12:00');
  const qh1 = lockRun('sh', ['-c', `echo qmax=$GOMAXPROCS qflags=[$GOFLAGS]; ${until(path.join(work, 'rel-qh1'))}`], { env: qenv });
  const qh2 = lockRun('sh', ['-c', until(path.join(work, 'rel-qh2'))], { env: qenv });
  await waitSlots(qenv.AIMEBU_TEST_QUEUE, 2, 'outside the window both slots run');
  // Both slots being held does not mean qh1's child has spoken yet: wait for its echo before asserting on it, the way every other
  // assertion here waits for the output it reads.
  await waitFor(() => qh1.out.includes('qmax='), 'the uncapped quiet-hours holder printed its env');
  assert.match(qh1.out, /qmax= qflags=\[\]/, 'outside the window the child is not capped');
  assert.doesNotMatch(qh1.err, /quiet hours/, 'outside the window there is no quiet notice');
  fs.writeFileSync(path.join(work, 'rel-qh1'), '');
  fs.writeFileSync(path.join(work, 'rel-qh2'), '');
  assert.deepEqual(await Promise.all([qh1.done, qh2.done]), [0, 0]);
  setClock('01:00');
  const qn1 = lockRun('sh', ['-c', `echo qmax=$GOMAXPROCS qflags=[$GOFLAGS]; ${until(path.join(work, 'rel-qn1'))}`], { env: qenv });
  await waitFor(() => qn1.out.includes('qmax=2'), 'the quiet holder is running and capped');
  assert.match(qn1.out, /qflags=\[-p=2\]/, 'go test gets -p=2 through GOFLAGS');
  assert.match(qn1.err, /quiet hours \(22:00-09:00\) are on: one slot at a time/, 'the quiet notice says why the run is capped');
  const qn2 = lockRun('sh', ['-c', until(path.join(work, 'rel-qn2'))], { env: qenv });
  await waitFor(() => qn2.err.includes('waiting for the test lock'), 'the second quiet holder reports');
  assert.match(qn2.err, /held by 1 of 1 slots:/, 'quiet hours hold the lock to one slot');
  assert.equal(qn2.out, '', 'the second quiet holder waits for the first to end');

  // An exclusive run inside the window needs every core, so it waits for the window to end instead — in its own words, not as a queue
  // wait — and starts once the injected clock passes 09:00.
  const qex = lockRun('sh', ['-c', `echo qex-ran; ${until(path.join(work, 'rel-qex'))}`], { env: qenv, exclusive: true });
  await waitFor(() => qex.err.includes('waiting for quiet hours'), 'the exclusive run waits for quiet hours to end');
  assert.match(qex.err, /waiting for quiet hours \(22:00-09:00\) to end/, 'the quiet wait line names the window and says why');
  assert.equal(qex.err.split('\n').filter(l => l.startsWith('waiting for the test lock')).length, 0, 'the quiet wait is not a queue wait');
  assert.equal(qex.out, '', 'the exclusive run does not start inside the window');

  // The waiting lines keep coming while a run waits: the lock script prints a status line at least every 5 minutes (its default report
  // cadence is 60 s), so a run_command job that sits in the queue — the quiet-hours wait included — keeps its log growing and is never
  // called stalled by the supervisor's stall watchdog. This run names no AIMEBU_TEST_LOCK_REPORT, so it proves the default cadence.
  const cadenceEnv = { ...qenv, AIMEBU_TEST_LOCK: path.join(work, 'cadence-lock'), AIMEBU_TEST_QUEUE: path.join(work, 'cadence-queue') };
  delete cadenceEnv.AIMEBU_TEST_LOCK_REPORT;
  const qex2 = lockRun('sh', ['-c', `echo qex-ran2; ${until(path.join(work, 'rel-qex'))}`], { env: cadenceEnv, exclusive: true });
  {
    const deadline = Date.now() + 90 * 1000;
    while (qex2.err.split('\n').filter(l => l.startsWith('waiting for quiet hours')).length < 2) {
      if (Date.now() > deadline) {
        assert.fail(`the default cadence did not repeat the quiet wait line within 90 s: ${qex2.err}`);
      }
      await sleep(200);
    }
  }
  assert.ok(qex2.err.split('\n').filter(l => l.startsWith('waiting for quiet hours')).length >= 2,
    'the quiet-hours wait reports again within the default cadence (well under 5 min)');

  setClock('09:01');
  fs.writeFileSync(path.join(work, 'rel-qn1'), '');
  fs.writeFileSync(path.join(work, 'rel-qn2'), '');
  await waitFor(() => qex.out.includes('qex-ran'), 'the exclusive run starts once the window is over');
  fs.writeFileSync(path.join(work, 'rel-qex'), '');
  assert.deepEqual(await Promise.all([qn1.done, qn2.done, qex.done, qex2.done]), [0, 0, 0, 0]);
  assert.equal(liveSlots(qenv.AIMEBU_TEST_QUEUE).length, 0, 'no slot tokens are left behind');

  // An exclusive run arriving first inside quiet hours is parked outside the
  // ticket queue. A later slot command can still run before the window ends.
  const parkedEnv = { ...env, AIMEBU_TEST_LOCK: path.join(work, 'park-lock'), AIMEBU_TEST_QUEUE: path.join(work, 'park-queue'),
    AIMEBU_TEST_LOCK_SLOTS: '1', AIMEBU_TEST_LOCK_QUIET: '22:00-09:00', AIMEBU_TEST_LOCK_NOW: path.join(work, 'park-clock') };
  fs.writeFileSync(parkedEnv.AIMEBU_TEST_LOCK_NOW, '01:00\n');
  const parked = lockRun('echo', ['exclusive-ran'], { env: parkedEnv, exclusive: true });
  await waitFor(() => parked.err.includes('waiting for quiet hours'), 'the earlier exclusive run parks');
  assert.deepEqual(fs.readdirSync(parkedEnv.AIMEBU_TEST_QUEUE).filter(f => f.endsWith('.ticket')), [], 'a parked run owns no ticket');
  const laterSlot = lockRun('echo', ['slot-ran'], { env: parkedEnv });
  assert.equal(await laterSlot.done, 0, 'a later slot command finishes during quiet hours');
  assert.equal(laterSlot.out, 'slot-ran\n');
  assert.equal(parked.out, '', 'the earlier exclusive run is still parked');
  fs.writeFileSync(parkedEnv.AIMEBU_TEST_LOCK_NOW, '09:01\n');
  assert.equal(await parked.done, 0);
  assert.equal(parked.out, 'exclusive-ran\n');

  // A malformed window is a usage error, like a bad slot count.
  assert.equal(spawnSync('sh', [script, 'true'], { env: { ...env, AIMEBU_TEST_LOCK_QUIET: '25:00-09:00' } }).status, 2, 'a malformed quiet window is a usage error');
  assert.equal(spawnSync('sh', [script, 'true'], { env: { ...env, AIMEBU_TEST_LOCK_QUIET: '22:00-09:00-10:00' } }).status, 2, 'a window with two dashes is a usage error');
  assert.equal(spawnSync('sh', [script, 'true'], { env: { ...env, AIMEBU_TEST_LOCK_QUIET: '22:00' } }).status, 2, 'a one-sided quiet window is a usage error');

  // Each schedule names days and an optional core cap. The crossing window
  // belongs to Friday even after midnight, and the smallest overlapping cap wins.
  const scheduleRun = (spec, clock) => spawnSync('sh', [script, 'sh', '-c', 'printf "cores=%s flags=%s\n" "$GOMAXPROCS" "$GOFLAGS"'], {
    env: { ...env, AIMEBU_TEST_LOCK: path.join(work, 'multi-lock'), AIMEBU_TEST_QUEUE: path.join(work, 'multi-queue'),
      AIMEBU_TEST_LOCK_QUIET: spec, AIMEBU_TEST_LOCK_NOW: clock, GOFLAGS: '-x -p=99' }, encoding: 'utf8' });
  const overlapping = 'Fri 22:00-06:00/4;Sat 01:00-03:00/2';
  const overlap = scheduleRun(overlapping, 'Sat 02:00');
  assert.equal(overlap.status, 0);
  assert.match(overlap.stdout, /cores=2 flags=-x -p=99 -p=2/, 'the lowest cap wins over a caller flag');
  assert.match(scheduleRun('Fri 22:00-06:00/4', 'Sat 02:00').stdout, /cores=4/, 'a Friday window remains active early Saturday');
  assert.match(scheduleRun('Fri 22:00-06:00/4', 'Fri 02:00').stdout, /cores= flags=-x -p=99/, 'the Friday window does not begin early Friday');
  assert.match(scheduleRun('Mon-Fri 09:00-18:00/3;Sat,Sun 10:00-11:00', 'Tue 12:00').stdout, /cores=3/, 'weekday range');
  assert.match(scheduleRun('Mon-Fri 09:00-18:00/3;Sat,Sun 10:00-11:00', 'Sun 10:30').stdout, /cores=2/, 'weekend set uses default cores');
  assert.match(scheduleRun('22:00-09:00', 'Tue 23:00').stdout, /cores=2/, 'legacy window remains valid');
  for (const bad of ['Mon-Foo 09:00-18:00', 'Mon, 09:00-18:00', 'Mon 25:00-18:00', 'Mon 09:00-18:00/0', 'Mon 09:00-18:00/x', 'Mon 09:00-18:00;', 'Fri-Mon 09:00-18:00']) {
    assert.equal(scheduleRun(bad, 'Mon 12:00').status, 2, `${bad} is a usage error`);
  }
  const multiClock = path.join(work, 'multi-clock');
  fs.writeFileSync(multiClock, 'Sat 02:00\n');
  const multiExclusive = lockRun('echo', ['after-all-windows'], { exclusive: true, env: {
    ...env, AIMEBU_TEST_LOCK: path.join(work, 'multi-ex-lock'), AIMEBU_TEST_QUEUE: path.join(work, 'multi-ex-queue'),
    AIMEBU_TEST_LOCK_QUIET: overlapping, AIMEBU_TEST_LOCK_NOW: multiClock } });
  await waitFor(() => multiExclusive.err.includes('waiting for quiet hours'), 'exclusive waits during overlapping schedules');
  fs.writeFileSync(multiClock, 'Sat 06:01\n');
  assert.equal(await multiExclusive.done, 0);
  assert.equal(multiExclusive.out, 'after-all-windows\n');

  console.log('test-lock: ok');
})().catch(e => { console.error(e); process.exitCode = 1; }).finally(() => { fs.rmSync(work, { recursive: true, force: true }); if (process.exitCode) setTimeout(() => process.exit(1), 300); });
