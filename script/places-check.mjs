/* Plays the page (make wasm, or a copy made as Development's browser section says) in
   Playwright's Chromium, headless, against a native -serve host on loopback, and holds
   its places to what a player meets across tabs: two tabs each hold a place of their
   own under its lock, and a tab opened after one of them closed takes that one's back,
   as the host's roster shows. One line a check; the first failure ends the run. */
import { spawn } from 'node:child_process';
import fs from 'node:fs';
import http from 'node:http';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { createRequire } from 'node:module';

// require, not import: it finds a playwright installed globally (NODE_PATH) too
const { chromium } = createRequire(import.meta.url)('playwright');

class Failed extends Error {}
const ok = function(line) { console.log('ok    ' + line); };
const fail = function(check, reason) { throw new Failed(check + ': ' + reason); };

const [dir, binary] = process.argv.slice(2).map(function(arg) { return path.resolve(arg); });
if (process.argv.length !== 4 || !fs.existsSync(path.join(dir, 'vif.wasm')) || !fs.existsSync(binary)) {
    console.error('usage: node script/places-check.mjs <page directory holding vif.wasm> <native vif binary>');
    process.exit(2);
}

const TYPES = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.wasm': 'application/wasm',
    '.woff2': 'font/woff2', '.svg': 'image/svg+xml', '.png': 'image/png' };
const files = http.createServer(function(req, res) {
    const at = path.join(dir, path.normalize(decodeURIComponent(new URL(req.url, 'http://x').pathname)));
    if (!at.startsWith(dir + path.sep) || !fs.existsSync(at) || !fs.statSync(at).isFile()) {
        res.writeHead(404).end();
        return;
    }
    res.writeHead(200, { 'Content-Type': TYPES[path.extname(at)] || 'application/octet-stream' });
    fs.createReadStream(at).pipe(res);
});
// The browser's only way off the machine: Chromium's own calls home end here.
const sink = http.createServer(function(req, res) { res.writeHead(502).end(); });
sink.on('connect', function(req, socket) { socket.end('HTTP/1.1 502 Bad Gateway\r\n\r\n'); });

const home = fs.mkdtempSync(path.join(os.tmpdir(), 'vif-places-check-'));
let host = null, browser = null, status = 0, said = '', probe = 0;
try {
    await listen(files);
    await listen(sink);
    const door = await freePort();
    probe = await freePort();
    host = spawn(binary, ['-serve', 'ws://127.0.0.1:' + door, '-probe', '127.0.0.1:' + probe], {
        env: { PATH: process.env.PATH, HOME: home, XDG_CONFIG_HOME: path.join(home, 'config'),
            XDG_STATE_HOME: path.join(home, 'state'), XDG_DATA_HOME: path.join(home, 'data'), XDG_CACHE_HOME: path.join(home, 'cache') },
        stdio: ['ignore', 'pipe', 'pipe'],
    });
    for (const out of [host.stdout, host.stderr]) out.on('data', function(chunk) { said = (said + chunk).slice(-4000); });
    if (!await until(function() { return reachable(door); }, 15000)) fail('the host serves', 'nothing answers at ' + door + ': ' + said);
    browser = await chromium.launch({ headless: true, args: ['--proxy-server=http://127.0.0.1:' + sink.address().port] });
    await check(await browser.newContext(), 'http://127.0.0.1:' + files.address().port + '/index.html?arg=' +
        encodeURIComponent('-join=ws://127.0.0.1:' + door));
} catch (err) {
    if (!(err instanceof Failed)) throw err;
    console.error('FAIL  ' + err.message);
    status = 1;
} finally {
    if (browser) await browser.close();
    if (host) host.kill('SIGKILL');
    for (const server of [files, sink]) {
        server.closeAllConnections();
        server.close();
    }
    fs.rmSync(home, { recursive: true, force: true });
}
process.exit(status);

async function check(context, url) {
    const first = await play(context, url, 1, 'the first tab', 'none');
    const [mine] = first.held;
    ok('a tab that joins holds the place it plays under, its entry kept: ' + mine);

    const second = await play(context, url, 2, 'a second tab', 'none');   // the one place kept is the first tab's, held
    const theirs = second.held.find(function(name) { return name !== mine; });
    if (!theirs || !second.held.includes(mine)) fail('a second tab holds a place of its own', 'the tabs hold ' + second.held.join(', '));
    ok('a second tab holds a place of its own beside the first: ' + theirs);

    await second.tab.close();
    const left = await settle(first.tab, function(state) { return state.roster.away === 1 && state.held.length === 1; });
    if (!left.done || left.held[0] !== mine || !left.kept.includes(theirs)) {
        fail('a closed tab lets its place go and leaves its entry', shown(left));
    }
    ok('a closed tab lets its place go and leaves its entry, its cursor waiting on the host: ' + theirs);

    const third = await play(context, url, 2, 'a tab opened after it');
    if (third.roster.away !== 0 || !third.held.includes(theirs)) fail('a tab opened after one closed takes its place back', shown(third));
    ok('a tab opened after one closed takes its place back: ' + theirs);

    await third.tab.close();
    const waiting = await settle(first.tab, function(state) { return state.roster.away === 1 && state.held.length === 1; });
    if (!waiting.done) fail('the closed tab\'s place waits again', shown(waiting));
    const other = await context.newPage();
    await other.goto(url + encodeURIComponent('/0123456789abcdef'));   // the same door, another session's name
    await other.waitForSelector('#loading.ask', { timeout: 60000 }).catch(function() {
        fail('a join of another game starts', 'the page never asked for its press');
    });
    await new Promise(function(resolve) { setTimeout(resolve, 500); });   // the button waits on the locks' answer
    if (await other.isVisible('#identity')) {
        fail('a join of another game is offered no reset', 'the identity button shows where this browser keeps no place');
    }
    await other.close();
    ok('a join of another game is offered no identity to reset, with a place kept in this one');
    const fresh = await play(context, url, 2, 'a tab joining under a new identity', 'reset');
    if (fresh.roster.away !== 0 || fresh.kept.includes(theirs)) {
        fail('a tab that resets its identity gives up the place kept', shown(fresh));
    }
    ok('a tab that resets its identity holds a place of its own, the one kept given up on the host and here: ' + theirs);

    const named = await context.newPage();
    await named.goto(url + '&arg=' + encodeURIComponent('-place=new'));
    await named.waitForSelector('#loading.ask', { timeout: 60000 }).catch(function() {
        fail('a launch that names a new identity starts', 'the page never asked for its press');
    });
    if (/place/.test(named.url())) fail('a launch that names a new identity forgets it once read', 'its address stays ' + named.url());
    await named.close();
    ok('a launch that names a new identity keeps it off its address, so a later load does not reset again');
}

/* play opens a tab on url, starts it at the start screen's press, and waits until the
   host plays want tabs' cursors and the origin holds as many place locks, each over an
   entry it keeps and no more entries than locks: the tab seated under a place. identity
   is what its start screen does first: 'reset' its identity, or offer 'none' to reset. */
async function play(context, url, want, what, identity) {
    const tab = await context.newPage();
    await tab.goto(url);
    await tab.waitForSelector('#loading.ask', { timeout: 60000 }).catch(function() {
        fail(what + ' starts', 'the page never asked for its press');
    });
    if (identity === 'reset') {   // the start screen's identity button, by its key, then its window's Reset, which loads nothing
        await tab.waitForSelector('#identity:not([hidden])', { timeout: 10000 }).catch(function() {
            fail(what + ' starts', 'the start screen of a browser that keeps a place offers no identity button');
        });
        await tab.keyboard.press('!');
        const asked = await tab.waitForSelector('dialog.sheet[open]', { timeout: 5000 }).catch(function() { return null; });
        if (!asked) fail(what + ' starts', 'the identity button\'s key opened no window');
        const text = await asked.innerText();
        if (!/Reset Identity/.test(text) || !/under a new one/.test(text)) fail(what + ' starts', 'the window reads "' + text + '"');
        const off = await tab.evaluate(function() {
            const box = function(el) { return el.getBoundingClientRect(); };
            const sheet = box(document.querySelector('dialog.sheet[open]'));
            const buttons = [...document.querySelectorAll('dialog.sheet[open] .actions button')].map(box);
            return Math.abs((buttons[0].left + buttons[buttons.length - 1].right) / 2 - (sheet.left + sheet.right) / 2);
        });
        if (off > 1) fail(what + ' starts', 'the window\'s buttons sit ' + off + 'px off its center');
        const address = tab.url();
        await tab.keyboard.press('Enter');
        await tab.waitForSelector('#identity-note:not([hidden])', { timeout: 5000 }).catch(function() {
            fail(what + ' starts', 'the start screen says nothing of the identity reset');
        });
        if (tab.url() !== address || await tab.isVisible('#identity')) {
            fail(what + ' starts', 'a reset loaded the page again, at ' + tab.url() + ', or still offers itself');
        }
    } else if (identity === 'none') {
        await new Promise(function(resolve) { setTimeout(resolve, 500); });   // the button waits on the locks' answer
        if (await tab.isVisible('#identity')) fail(what + ' starts', 'it is offered an identity to reset with no place of its game waiting');
    }
    const view = tab.viewportSize();
    await tab.mouse.click(view.width / 2, view.height / 2);
    const seated = await settle(tab, function(state) {
        return state.roster.live === want && state.held.length === want && state.kept.length === want &&
            state.held.every(function(name) { return state.kept.includes(name); });
    });
    if (!seated.done) fail(what + ' holds a place', shown(seated));
    return Object.assign({ tab: tab }, seated);
}

// settle polls the origin's place locks and entries and the host's roster until done
// holds of them, or 60 s.
async function settle(tab, done) {
    let state = null;
    const read = async function() {
        const roster = await rosterOfHost();
        state = await tab.evaluate(async function() {
            const names = function(list) {
                return list.filter(function(name) { return name.startsWith('vif.place/'); })
                    .map(function(name) { return name.slice('vif.place/'.length); }).sort();
            };
            return { held: names((await navigator.locks.query()).held.map(function(lock) { return lock.name; })),
                kept: names(Object.keys(localStorage)) };
        });
        state.roster = roster;
        return done(state);
    };
    for (const end = Date.now() + 60000; Date.now() < end;) {
        if (await read()) return Object.assign({ done: true }, state);
        await new Promise(function(resolve) { setTimeout(resolve, 250); });
    }
    return Object.assign({ done: await read() }, state);
}

function shown(state) {
    return 'held ' + state.held.join(', ') + '; kept ' + state.kept.join(', ') + '; the host plays ' + state.roster.live +
        ' cursor(s), ' + state.roster.away + ' waiting';
}

/* rosterOfHost reads the host's cursors as its probe publishes them each tick: live,
   driven by a guest's link, and away, a Wraith waiting for its player's return. */
async function rosterOfHost() {
    const slots = {};
    for (const line of (await (await fetch('http://127.0.0.1:' + probe + '/metrics')).text()).split('\n')) {
        const field = /^vif_player_(\d+)_(entity|peer|wraith) (\d+)$/.exec(line);
        if (field) (slots[field[1]] = slots[field[1]] || {})[field[2]] = Number(field[3]);
    }
    const cursors = Object.values(slots).filter(function(slot) { return slot.entity > 0; });
    return { live: cursors.filter(function(slot) { return !slot.wraith && slot.peer > 1; }).length,
        away: cursors.filter(function(slot) { return slot.wraith; }).length };
}

// until polls a condition the platform gives no event for
async function until(done, ms) {
    for (const end = Date.now() + ms; Date.now() < end;) {
        if (await done()) return true;
        await new Promise(function(resolve) { setTimeout(resolve, 100); });
    }
    return done();
}

function listen(server) {
    return new Promise(function(resolve) { server.listen(0, '127.0.0.1', resolve); });
}

function freePort() {
    return new Promise(function(resolve, reject) {
        const probe = net.createServer().once('error', reject);
        probe.listen(0, '127.0.0.1', function() {
            const port = probe.address().port;
            probe.close(function() { resolve(port); });
        });
    });
}

function reachable(port) {
    return new Promise(function(resolve) {
        const conn = net.connect(port, '127.0.0.1');
        conn.once('connect', function() { conn.destroy(); resolve(true); });
        conn.once('error', function() { resolve(false); });
    });
}
