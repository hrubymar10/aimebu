// Comparison images of the room lists on an isolated scratch server.
'use strict';
const { gotoPage } = require('./page-goto.cjs');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { execFileSync } = require('node:child_process');
const { scratch, MODULES } = require('./scratch-server.cjs');

const out = path.resolve(process.argv[2] || '.tmp/shots/sidebar');
const names = ['Harbor', 'Compass', 'Lantern', 'Maple', 'Cedar', 'Meadow', 'Quarry', 'Orchard', 'Ridge', 'Willow', 'Beacon', 'The very long coastal research project'];
const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));

async function main() {
  fs.mkdirSync(out, { recursive: true });
  const server = await scratch({ env: MODULES });
  const folderRoot = fs.mkdtempSync(path.join(fs.realpathSync(os.tmpdir()), 'sidebar-shots-'));
  let context;
  try {
    const call = await server.ownerClient(), projects = [], rooms = [];
    for (const [index, name] of names.entries()) {
      const folder = path.join(folderRoot, `project-${index}`);
      fs.mkdirSync(folder);
      execFileSync('git', ['init', '-q'], { cwd: folder });
      const made = await call('/api/projects', { method: 'POST', body: { name, folder } });
      if (made.status !== 201 && made.status !== 200) throw new Error(`project ${index}: ${made.status} ${JSON.stringify(made.body)}`);
      const project = made.body; projects.push(project);
      const task = await call(`/api/projects/${project.id}/rooms`, { method: 'POST', body: { title: ['Weekly planning', 'Release notes', 'Review a design', 'Research summary'][index % 4] } });
      if (task.status !== 201 && task.status !== 200) throw new Error(`room ${index}: ${task.status} ${JSON.stringify(task.body)}`);
      const listed = await call(`/api/projects/${project.id}/rooms`);
      rooms.push(...listed.body);
    }
    // The screenshot fixture adds live state to the API-created rooms, so every layout sees the same snapshot.
    const prepared = rooms.map((room, index) => ({ ...room, member_count: room.member_count || 3,
      last_activity_at: new Date(Date.now() - index * 450000).toISOString(),
      last_message_body: ['The draft is ready for review', 'I will check the next step', 'A short update from the team'][index % 3],
      unread_count: index % 4 === 0 ? 12 - index % 3 : 0,
      attention_count: room.kind === 'task' && room.project_id === projects[1].id ? 2 : 0,
      attention_open: room.kind === 'task' && room.project_id === projects[1].id ? 1 : 0,
      working: room.kind === 'task' && [projects[0].id, projects[3].id].includes(room.project_id) }));
    prepared.push({ id: 'dm-nina-quin', project_id: projects[0].id, kind: 'dm', title: 'nina & quin', lifecycle: 'open', member_count: 2, unread_count: 4, last_message_body: 'Can we review the draft today?', last_activity_at: new Date().toISOString() });
    prepared.push({ id: 'dm-maribel-theodore', project_id: projects[1].id, kind: 'dm', title: 'maribel & theodore-long-name', lifecycle: 'open', member_count: 2, unread_count: 1, last_message_body: 'I have the updated sketches', last_activity_at: new Date().toISOString() });
    context = await server.context();
    for (const layout of ['asis', 'a', 'b', 'c']) for (const theme of ['dark', 'high-contrast-dark']) {
      const page = await server.open({ width: 1280, height: 900, context });
      await gotoPage(page, server.origin);
      if (layout === 'asis' && theme === 'dark') await server.signIn(page);
      await gotoPage(page, `${server.origin}?sidebar=${layout}`);
      await page.waitForFunction(() => document.querySelector('#welcome-continue') || !document.querySelector('#app-view').hidden, { timeout: 60000 });
      if (await page.$('#welcome-continue')) { await page.waitForSelector('#welcome-continue:not([inert])'); await page.click('#welcome-continue'); }
      await page.waitForSelector('#app-view:not([hidden])', { timeout: 60000 });
      await page.addStyleTag({ content: '#onboarding-view, #welcome-view, #app-dialog, #startup-status { display: none !important; } #app-view[hidden] { display: grid !important; } #app-view[aria-busy] > * { opacity: 1 !important; }' });
      await page.evaluate(async ({ projects, rooms, theme }) => {
        document.querySelector('#onboarding-view').hidden = true;
        document.querySelector('#app-dialog')?.close();
        document.querySelector('#welcome-view')?.remove();
        document.querySelector('#app-view').hidden = false;
        document.querySelector('#app-view').removeAttribute('aria-busy');
        document.querySelector('#app-view').removeAttribute('inert');
        if (theme === 'dark') delete document.documentElement.dataset.theme;
        else document.documentElement.dataset.theme = theme;
        const old = document.querySelector('#projects'), host = old.cloneNode(false);
        old.replaceWith(host);
        const { Sidebar } = await import('/js/pages/sidebar/page.js');
        const list = new Sidebar(host, () => {});
        for (const project of projects) list.projects.set(project.id, project);
        for (const room of rooms) list.rooms.set(room.id, room);
        list.store.statusNow(projects[0].id);
        for (const project of projects.slice(1)) list.store.statusNow(project.id);
        list.render(); list.releaseFolds();
        for (const room of rooms.filter(room => room.kind === 'home').slice(0, 2)) list.store.collapsedRooms.delete(room.id);
        list.store.version.value++;
        window.__shotList = list;
      }, { projects, rooms: prepared, theme });
      await page.waitForFunction(layout => document.querySelector('#projects')?.dataset.sidebarLayout === layout, {}, layout);
      if (layout === 'c') await page.$$eval('#projects .activity-project', items => items.slice(0, 2).forEach(item => { item.open = true; }));
      const projectCount = await page.evaluate(layout => layout === 'b' ? document.querySelectorAll('#projects .rail-project').length : layout === 'c' ? document.querySelectorAll('#projects .activity-project').length : document.querySelectorAll('#projects > .room-group').length, layout);
      if (projectCount < 12) throw new Error(`room list did not render for ${layout}: ${projectCount} projects`);
      if (!await page.$eval('.sidebar', node => node.getBoundingClientRect().width > 100)) throw new Error(`sidebar is not visible for ${layout}`);
      await sleep(250);
      await (await page.$('.sidebar')).screenshot({ path: path.join(out, `${layout}-${theme === 'dark' ? 'dark' : 'hc-dark'}.png`) });
      if (theme === 'dark') {
        await page.setViewport({ width: 390, height: 844, deviceScaleFactor: 2 });
        await page.evaluate(() => {
          document.querySelector('#app-view').classList.add('chat-open', 'rooms-open');
          for (const room of window.__shotList.store.rooms.values()) if (room.kind === 'home') window.__shotList.store.collapsedRooms.delete(room.id);
          window.__shotList.store.touch();
        });
        if (layout === 'c') await page.$$eval('#projects .activity-project', items => items.slice(0, 2).forEach(item => { item.open = true; }));
        await sleep(250);
        await page.screenshot({ path: path.join(out, `${layout}-phone.png`) });
      }
      await page.evaluate(() => window.__shotList?.destroy());
      await page.close();
    }
    if (server.errors.length) throw new Error(server.errors.join('\n'));
    console.log(`sidebar screenshots: ${fs.readdirSync(out).filter(name => name.endsWith('.png')).length}`);
  } finally {
    await context?.close();
    await server.stop();
    fs.rmSync(folderRoot, { recursive: true, force: true });
  }
}
main().catch(error => { console.error(error); process.exitCode = 1; });
