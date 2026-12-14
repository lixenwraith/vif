(function() {
    'use strict';

    /* The files beside the page, by the names web/ gives them. A site that
       publishes them under other names, as content-hashed ones, says so on this
       script's element: data-wasm, data-worker, data-exec (wasm_exec.js) and
       data-audio (audio-worklet.js). A copy of the page others cannot open by its
       own address names the page a shared link opens instead: data-share. */
    const files = (document.currentScript && document.currentScript.dataset) || {};
    const WASM_PATH = files.wasm || 'vif.wasm';
    const WORKER_PATH = files.worker || 'worker.js';
    const EXEC_PATH = files.exec || 'wasm_exec.js';
    const AUDIO_PATH = files.audio || 'audio-worklet.js';
    const SHARE_PAGE = files.share || '';

    /* The screen, the keys and the pointer are TerminalPage's, the terminal module's
       script ahead of this one in terminal.js. A cell opens CELL CSS pixels tall and
       half as wide, the aspect the game is authored at; a phone starts at 6, which
       holds the map's width in its screen. A zoom moves it within the range Go
       names, Android's too, and Go keeps the cell it leaves. */
    const touch = TerminalPage.touch;
    const CELL = touch && Math.min(screen.width, screen.height) < 600 ? 6 : 16;

    const input = document.getElementById('input');
    let page = null;   // TerminalPage's page, once open: the program is reached through it

    // === Start screen ===
    /* Every page opens on Android's start screen: the logo, the loading line, which
       asks for the start once the program is compiled, and ? for the controls. The
       Worker holds that program until one tap, click or key press, made at any point
       of the download or compile; the press opens the sound too, as a context made
       inside one plays from the first buffer. */
    const start = document.getElementById('start');
    const help = document.getElementById('help');
    const linkCode = document.getElementById('share-qr');   // the share button's QR code
    const identity = document.getElementById('identity');   // asks to reset the identity a join takes
    const identityNote = document.getElementById('identity-note');   // says a reset waits for the start
    // The question it asks, as the terminal's start screen and the menu word it
    const ASK_TITLE = 'Reset Identity';
    const ASK_TEXT = 'This clears your saved identity for this game and joins you under a new one. Your progress in this session will be lost.';
    const ASK_KEY = '!';   // the button's glyph is its key
    const PLACE_WAITS_MS = 121000;   // how long a game keeps a place nobody plays, from its last write here
    const RESET_ARG = '-place=new';   // a reset as a launch names it
    const PROMPT = touch ? 'Tap to start' : 'Click or press a key to start';
    // The named keys that start the game: Escape, Tab and the F keys stay the
    // browser's and the screen's, as do chords
    const START_KEYS = /^(Enter|Backspace|Delete|Arrow(Up|Down|Left|Right)|Home|End|Page(Up|Down)|Insert)$/;
    let ready = false;      // the program is compiled and held for the start
    let tapped = false;     // the tap, click or key press came
    let fresh = false;      // the identity the join takes was reset here, for the program to ask of
    let startCode = null;   // the start key held down, which starts the game as it comes up

    function wireStart() {
        const controls = document.getElementById('controls');
        const title = touch ? 'Touch controls' : 'Mouse and keyboard';
        document.getElementById('help-title').textContent = title;
        document.getElementById(touch ? 'help-touch' : 'help-mouse').hidden = false;
        controls.setAttribute('aria-label', title);
        start.hidden = false;
        // A tap here leaves focus where it is: on the field, once the program loaded.
        // One while the link's code is open closes it alone.
        let closing = false;
        start.addEventListener('pointerdown', function(e) {
            e.preventDefault();
            closing = linkCode.matches(':popover-open');
        });
        // Anywhere but a button starts the game, or returns to the one kept behind.
        start.addEventListener('click', function(e) {
            if (e.target.closest('button') || closing) return;
            if (away) resume(); else begin();
        });
        document.addEventListener('keydown', startKey, true);
        document.addEventListener('keyup', startKey, true);
        document.getElementById('menu-reload').addEventListener('click', function() { location.reload(); });
        document.getElementById('menu-solo').addEventListener('click', playSolo);
        identity.addEventListener('click', askIdentity);
        document.getElementById('share').addEventListener('click', share);
        linkCode.addEventListener('beforetoggle', function(e) {
            if (e.newState === 'open' && !drawCode(shareLink())) e.preventDefault();
        });
        // The ? sits nearer the edge than the window, and would show past its corner.
        controls.addEventListener('click', function() { controls.hidden = true; help.showModal(); });
        help.addEventListener('close', function() { controls.hidden = false; });
        document.getElementById('help-close').addEventListener('click', function() { help.close(); });
        help.addEventListener('click', function(e) { if (e.target === help) help.close(); });   // the backdrop
    }

    /* A key starts the game as a click does, on its release, and the game sees
       none of it: neither its press nor its repeats while held. Keys are the
       window's while it is open and the ?'s while it has focus. Back from a game,
       a key returns to it the same way. */
    function startKey(e) {
        // Escape closes the link's code here: the field focus stays on cancels it.
        if (e.key === 'Escape' && linkCode.matches(':popover-open')) {
            e.preventDefault();
            e.stopPropagation();
            if (e.type === 'keydown') linkCode.hidePopover();
            return;
        }
        if ((tapped && !away) || help.open || (sheet && sheet.el.open) || e.target.closest('button')) return;
        // The identity button's key presses it, and starts nothing
        if (e.key === ASK_KEY && !identity.hidden) {
            e.preventDefault();
            e.stopPropagation();
            if (e.type === 'keydown' && !e.repeat) askIdentity();
            return;
        }
        if (e.type === 'keyup') {
            if (e.code !== startCode) return;
        } else if (e.isComposing || e.ctrlKey || e.altKey || e.metaKey
            || ([...e.key].length !== 1 && !START_KEYS.test(e.key))) {
            return;
        }
        e.preventDefault();
        e.stopPropagation();
        if (e.type === 'keyup') {
            if (away) resume(); else begin();
        } else {
            startCode = e.code;
            if (!audio) openAudio();   // in the press: a release lets no sound start on some browsers
        }
    }

    // begin is the start screen's tap, click or key: the program runs from it, now
    // or once compiled. The loading line turns the button it asks with from then.
    function begin() {
        if (tapped) return;
        tapped = true;
        identity.hidden = identityNote.hidden = true;
        document.getElementById('loading').classList.add('ask');
        page.focus();   // keys follow, in a frame that had no focus too
        if (!audio) openAudio();
        if (ready) run();
    }

    function run() {
        if (!page.running) return;
        page.run();
        document.getElementById('loading').textContent = 'Starting…';
    }

    /* Launch arguments, from the page and from the query string. This is how a
       session reaches the build: the fleet page hands out ?arg=-join=<ws url>,
       and nothing here constructs or validates that URL — the allocator issued
       it and the browser's own CSP decides whether it may be opened. */
    function launchArguments() {
        const pageArgs = Array.isArray(window.VIF_ARGS) ? window.VIF_ARGS : [];
        const queryArgs = new URLSearchParams(window.location.search).getAll('arg');
        const args = pageArgs.concat(queryArgs);

        if (args.length > 64 || args.some(arg => typeof arg !== 'string' || arg.length > 1024)) {
            throw new Error('invalid vif launch arguments');
        }
        return ['vif'].concat(args);
    }

    /* A browser has no vif.toml: the settings a run writes back are kept in this
       site's storage, so the next visit starts as this one was left. A private
       window or a site whose storage is blocked refuses them; they last the run. */
    const SETTINGS_KEY = 'vif.settings';

    function keptSettings() {
        try {
            return localStorage.getItem(SETTINGS_KEY) || '';
        } catch (err) {
            return '';
        }
    }

    function keepSettings(text) {
        try {
            localStorage.setItem(SETTINGS_KEY, text);
        } catch (err) {
            notice('Settings not saved: ' + err.message.replace(/\.$/, '') + '.');
        }
    }

    /* Every tab of this site writes the one document: a run holds its lock across its
       read of what is kept and its write, so a change another tab kept since is
       written on, not over; without locks the read is what is kept as it asks. Each
       lock is the run's by name until it lets it go. */
    const settingsLocks = new Map();   // name → its release once held

    function onSettings(msg) {
        if (msg.op === 'release') {
            const release = settingsLocks.get(msg.name);
            settingsLocks.delete(msg.name);
            if (release) release();
            return;
        }
        const read = function() { page.send({ type: 'settings', id: msg.id, text: keptSettings() }); };
        if (!locked) return read();
        settingsLocks.set(msg.name, null);
        navigator.locks.request(SETTINGS_KEY, function() {
            if (!settingsLocks.has(msg.name)) return undefined;   // let go before it was held
            read();
            return new Promise(function(release) { settingsLocks.set(msg.name, release); });
        }).catch(read);
    }

    // An ended run cannot let go of the lock it held or waited for: the page does
    function letSettingsGo() {
        for (const release of settingsLocks.values()) if (release) release();
        settingsLocks.clear();
    }

    /* The places a run comes back to its session with, an entry a place in this site's
       storage, each held under a lock of its own name by the tab that plays under it or
       dials to prove it and let go as that tab closes, so any tab takes a closed one's
       back; no tab writes an entry it does not hold. Where locks are not offered each
       tab keeps its own (sessionStorage); refused, they last the run. */
    const PLACE_KEY = 'vif.place/';
    const locked = !!(navigator.locks && typeof navigator.locks.request === 'function');
    const placeStore = storageOf(locked ? 'localStorage' : 'sessionStorage');
    const heldPlaces = new Map();   // name → { holds, release, settled }
    const lettingGo = new Map();    // name → its last lock's settling

    function storageOf(name) {
        try {
            return window[name] || null;
        } catch (err) {
            return null;
        }
    }

    // The one document of every place older pages kept holds private keys nothing reads.
    for (const name of ['localStorage', 'sessionStorage']) {
        try {
            const kept = storageOf(name);
            if (kept) kept.removeItem('vif.places');
        } catch (err) {
            /* nothing kept */
        }
    }

    function readPlace(name) {
        try {
            const entry = JSON.parse(placeStore.getItem(PLACE_KEY + name));
            return entry && typeof entry.doc === 'string' ? entry : null;
        } catch (err) {
            return null;
        }
    }

    function writePlace(name, text) {
        try {
            placeStore.setItem(PLACE_KEY + name, JSON.stringify({ at: Date.now(), doc: text }));
            return true;
        } catch (err) {
            return false;   // the run keeps it
        }
    }

    // placeNames are the places kept, the longest unwritten first
    function placeNames() {
        const kept = [];
        try {
            for (let i = 0; i < placeStore.length; i++) {
                const key = placeStore.key(i);
                const entry = key.startsWith(PLACE_KEY) && readPlace(key.slice(PLACE_KEY.length));
                if (entry) kept.push({ name: key.slice(PLACE_KEY.length), at: entry.at });
            }
        } catch (err) {
            /* none kept */
        }
        kept.sort(function(a, b) { return a.at - b.at; });
        return kept.map(function(p) { return p.name; });
    }

    /* lockPlace takes name's lock for this tab, then granted: true with it held, false
       where another tab holds it or there, with none taken. A lock this tab is letting
       go is waited out first; without locks the tab holds every place it keeps. */
    function lockPlace(name, there, granted) {
        if (!locked) {
            const ok = there();
            if (ok) heldPlaces.set(name, { holds: 1 });
            granted(ok);
            return;
        }
        (lettingGo.get(name) || Promise.resolve()).then(function() {
            const settled = navigator.locks.request(PLACE_KEY + name, { ifAvailable: true }, function(lock) {
                if (!lock || !there()) {
                    granted(false);
                    return undefined;
                }
                return new Promise(function(release) {
                    heldPlaces.set(name, { holds: 1, release: release, settled: settled });
                    granted(true);
                });
            });
            settled.catch(function() { granted(false); });
        });
    }

    function letPlaceGo(name, held) {
        heldPlaces.delete(name);
        if (!held.release) return;
        const settled = held.settled.catch(function() {}).then(function() {
            if (lettingGo.get(name) === settled) lettingGo.delete(name);
        });
        lettingGo.set(name, settled);
        held.release();
    }

    // onPlace answers the program's ask of its places, one at a time, in order
    function onPlace(msg) {
        const answer = function(fields) { page.send(Object.assign({ type: 'place', id: msg.id }, fields)); };
        // A program that reads its places without asking of a reset is an older build,
        // kept by a cache: it takes one from its launch alone, so the page loads again.
        if (fresh && msg.op !== 'choice') {
            fresh = false;
            const url = new URL(location.href);
            url.searchParams.append('arg', RESET_ARG);
            location.replace(url.href);
            return;
        }
        const held = heldPlaces.get(msg.name);
        if (!placeStore) {
            if (msg.op !== 'release') answer({ held: false, names: [] });
            return;
        }
        switch (msg.op) {
        case 'names':
            answer({ names: placeNames() });
            break;
        case 'hold':
            if (held && readPlace(msg.name)) {
                held.holds++;
                answer({ held: true, text: readPlace(msg.name).doc });
            } else if (held) {
                answer({ held: false });
            } else {
                lockPlace(msg.name, function() { return !!readPlace(msg.name); }, function(ok) {
                    answer(ok ? { held: true, text: readPlace(msg.name).doc } : { held: false });
                });
            }
            break;
        case 'store':   // one held, or a new one, held from here
            if (held) {
                answer({ held: writePlace(msg.name, msg.text) });
            } else {
                lockPlace(msg.name, function() { return !readPlace(msg.name); }, function(ok) {
                    answer({ held: ok && writePlace(msg.name, msg.text) });
                });
            }
            break;
        case 'remove':
            if (held) {
                try {
                    placeStore.removeItem(PLACE_KEY + msg.name);
                } catch (err) {
                    /* gone with the run */
                }
                letPlaceGo(msg.name, held);
            }
            answer({ held: !!held });
            break;
        case 'release':
            if (held && --held.holds <= 0) letPlaceGo(msg.name, held);
            break;
        case 'choice':   // asked once, as the run reads its join: a reset is that join's alone
            answer({ fresh: fresh });
            fresh = false;
            break;
        }
    }

    /* What a bot learned, a document a population, is kept in this site's storage as
       the settings are, so a bot watched here learns on at the next visit. The names
       kept are told beside them, as a page's documents cannot be listed. Refused,
       what was learned lasts the run, which is said once. */
    const BOT_KEY = 'vif.bot/';
    let botRefused = false;

    function keptBots() {
        const kept = {};
        const names = [];
        try {
            for (let i = 0; i < localStorage.length; i++) {
                const key = localStorage.key(i);
                if (key.startsWith(BOT_KEY)) {
                    names.push(key.slice(BOT_KEY.length));
                    kept['bot/' + key.slice(BOT_KEY.length)] = localStorage.getItem(key) || '';
                }
            }
        } catch (err) {
            /* none kept */
        }
        kept.bots = names.join('\n');
        return kept;
    }

    function keepBot(name, text) {
        try {
            if (text) localStorage.setItem(BOT_KEY + name, text);
            else localStorage.removeItem(BOT_KEY + name);
        } catch (err) {
            if (!botRefused) notice('What the bot learned is not saved: ' + err.message.replace(/\.$/, '') + '.');
            botRefused = true;
        }
    }

    function showExit(code, reason) {
        if (code === 0) {
            showMessage('vif has exited.', false);
            return;
        }
        reason = (reason || 'exit code ' + code).replace(/\.$/, '');
        showMessage('vif stopped: ' + reason + '.', true);
    }

    // === WASM Loading ===
    const MB = 1048576; // 1024 * 1024 bytes in 1 Megabyte
    const fmtProgress = (received, total) => total
        ? (received / MB).toFixed(1) + ' / ' + (total / MB).toFixed(1) + ' MB'
        : (received / MB).toFixed(1) + ' MB';
    // A scenario link's files so far, which the run fetches one by one before its first frame
    const fmtFetched = msg => 'Fetching ' + msg.scenario + '… ' + msg.files + (msg.files === 1 ? ' file, ' : ' files, ')
        + (msg.bytes < MB ? (msg.bytes / 1024).toFixed(1) + ' kB' : (msg.bytes / MB).toFixed(1) + ' MB');
    // How far the sounds rendered, which they do beside the fetch and before the first frame
    const fmtSounds = msg => 'Sounds ' + Math.floor(Math.min(msg.rendered, 1) * 100) + '%';
    // The launch's steps after the start, a line each, as the terminal's start screen rows them
    const steps = { fetch: '', sounds: '' };
    function showStep(name, line) {
        steps[name] = line;
        document.getElementById('loading').textContent = [steps.fetch, steps.sounds].filter(Boolean).join('\n');
    }

    // What kept the program from loading or starting, worded by the stage TerminalPage names
    const FAILED = {
        wasm: function(reason) { return reason + '.'; },
        canvas: function(reason) { return 'vif needs a canvas, which this browser does not provide (' + reason + ').'; },
        load: function(reason) { return 'Failed to load vif (' + reason + ').'; },
        start: function(reason) { return 'Failed to start vif (' + reason + ').'; },
    };

    /* A joined page hidden for the away window (Go's parameter.SessionAwayWindow, which
       a Go test holds this to) leaves its session, playing or spectating: its Worker is
       ended, so the session sees the player go. Shown again after that long, ended
       here or frozen by the browser, the page reloads, which joins anew: a look
       elsewhere costs no reload, a forgotten tab no place or audience place for long. */
    const AWAY_MS = 2 * 60 * 1000;
    let hiddenAt = 0, leaveTimer = 0, left = false;

    function leave() {
        if (!document.hidden || !page.running) return;
        left = true;
        page.stop();
        closeAudio();
    }

    document.addEventListener('visibilitychange', function() {
        if (document.hidden) {
            if (joined && playing && page.running && !hiddenAt) {
                hiddenAt = Date.now();
                leaveTimer = setTimeout(leave, AWAY_MS);
            }
            return;
        }
        clearTimeout(leaveTimer);
        if (left || hiddenAt && Date.now() - hiddenAt >= AWAY_MS) location.reload();
        hiddenAt = 0;
    });

    // === Sound ===
    /* The start's press opens an AudioContext at the mixer's rate and loads the
       worklet (AUDIO_PATH) that plays through a ring the PCM the Worker posts once a
       sound plays; a muted game posts nothing. A context opened outside a gesture
       stays suspended, so each key or pointer resumes it; a buffer that arrives
       before it runs is dropped. */
    let audio = null;   // { ctx, node }, node once the worklet loaded

    function onAudio(data) {
        if (!audio) openAudio();
        if (audio.node && audio.ctx.state === 'running') audio.node.port.postMessage(data, [data.buffer]);
    }

    function openAudio() {
        audio = { ctx: null, node: null };
        let ctx;
        try {
            ctx = new AudioContext({ sampleRate: 44100 });
        } catch (err) {
            return;   // no sound on this browser; the game plays on
        }
        if (!ctx.audioWorklet) {
            ctx.close().catch(function() {});
            return;
        }
        audio.ctx = ctx;
        ctx.audioWorklet.addModule(AUDIO_PATH).then(function() {
            audio.node = new AudioWorkletNode(ctx, 'vif-speaker', { numberOfInputs: 0, outputChannelCount: [2] });
            audio.node.connect(ctx.destination);
        }).catch(function(err) {
            notice('No sound (' + err.message + ').');
        });
        // The events that count as a gesture: a mouse's press, a touch's release, a key.
        const wake = function() { if (ctx.state !== 'running') ctx.resume().catch(function() {}); };
        for (const type of ['pointerdown', 'pointerup', 'keydown']) document.addEventListener(type, wake, true);
        wake();
    }

    // An ended program's sound ends with it
    function closeAudio() {
        if (audio && audio.ctx) audio.ctx.close().catch(function() {});
    }

    // === Key strip ===
    /* A touch screen's strip: its keys (data-key) are TerminalPage's to send, its
       keyboard button raises or drops the system keyboard, as three taps on the status
       bar do, and its fullscreen button shows where the browser has an API for it,
       which iPhone Safari has not. */
    function wireStrip() {
        const fullButton = document.getElementById('full');
        document.getElementById('kbd').addEventListener('click', function() { page.toggleKeyboard(); });
        if (!document.fullscreenEnabled) return;
        fullButton.hidden = false;
        fullButton.addEventListener('click', toggleFullscreen);
        document.addEventListener('fullscreenchange', function() {
            fullButton.setAttribute('aria-pressed', document.fullscreenElement !== null);
        });
        function toggleFullscreen() {
            const done = document.fullscreenElement
                ? document.exitFullscreen()
                : document.documentElement.requestFullscreen({ navigationUI: 'hide' });
            done.catch(function() {});
        }
    }

    // keyboardShown follows the system keyboard asked for or dropped: Esc is at hand while typing
    function keyboardShown(up) {
        document.getElementById('kbd').setAttribute('aria-pressed', up);
        document.getElementById('esc').hidden = !up;
    }

    // notice shows a line at the top for a while, over a game that goes on
    function notice(msg) {
        const el = document.getElementById('notice');
        el.textContent = msg;
        el.hidden = false;
        setTimeout(function() { el.hidden = true; }, 5000);
    }

    // Every message here ends the run: it takes the place of the start screen and
    // the game, with a reload, and a solo game in place of a shared one that
    // refused or ended
    function showMessage(msg, isError) {
        const el = document.getElementById('loading');
        el.textContent = msg;
        el.classList.remove('hidden', 'ask');
        el.classList.toggle('error', isError);
        start.hidden = true;
        document.body.classList.add('ended');
        away = false;
        const actions = document.createElement('div');
        actions.className = 'actions';
        const again = button('Reload', function() { location.reload(); });
        actions.append(again);
        if (joined && isError) actions.append(button('Play solo', playSolo));
        el.append(actions);
        again.focus({ preventScroll: true });
    }

    function button(label, onClick) {
        const b = document.createElement('button');
        b.type = 'button';
        b.textContent = label;
        b.addEventListener('click', onClick);
        return b;
    }

    // soloArguments is args without the session they join or spectate, read as the
    // game's parser reads them (cmd/vif botArgs): a flag of one dash or two, its value
    // after = or as the next word, after -spectate's address a word not led by a dash
    // its slot, and -place, the place a join comes back to, with them.
    const sessionFlag = /^--?(join|spectate|place)(?:=(.*))?$/;
    function soloArguments(args) {
        const solo = [];
        for (let i = 0; i < args.length; i++) {
            const session = sessionFlag.exec(args[i]);
            if (!session) {
                solo.push(args[i]);
                continue;
            }
            if (session[2] === undefined) i++;
            if (session[1] === 'spectate' && i + 1 < args.length && !args[i + 1].startsWith('-')) i++;
        }
        return solo;
    }

    // === Back ===
    /* Back is the game's Escape, as on Android, which in Normal opens the menu, and
       a second back the start screen again over the game kept as it was, the menu
       closed on the way: a solo game waits for its player (away), a shared one goes
       on. A tap or key there returns to it, and back from there leaves the page. A
       browser passes over entries pushed without a gesture, so one press pushes both. */
    const launched = (function() {
        try {
            return launchArguments().slice(1);
        } catch (err) {
            return [];   // refused as the load starts, which says so
        }
    })();
    const joined = soloArguments(launched).length < launched.length;   // a session played in, or only spectated
    let playing = false;   // the first frame came
    let away = false;      // the start screen is up over the game
    let traps = 0;         // entries above the page's own for back to land on

    function arm() {
        if (!playing || away || !page.running) return;
        while (traps < 2) history.pushState({ vif: ++traps }, '');
    }

    window.addEventListener('popstate', function(e) {
        traps = (e.state && e.state.vif) || 0;
        if (away) return;
        if (!playing || !page.running) {   // nothing to keep: back leaves, as it would have
            history.back();
            return;
        }
        if (traps) page.send({ type: 'key', key: 'Escape', mods: 0 });
        else showAway();
    });

    function showAway() {
        away = true;
        // Its close goes before the away, which the run takes after it, so the pause
        // the menu held is the away's and not ended behind the screen
        if (menuJSON) {
            closeMenu();
            menuOp('close', '', '');
        }
        page.lost();
        page.send({ type: 'blur' });
        page.send({ type: 'away', away: true });
        page.setHidden(true);   // nothing drawn under it
        input.blur();
        document.getElementById('menu-line').textContent = touch
            ? 'Tap to return to the game' : 'Click or press a key to return to the game';
        // Reload is at hand here: some browsers keep this page from being pulled down to reload
        document.getElementById('menu-solo').hidden = !joined;
        document.getElementById('share').hidden = !joined;
        document.getElementById('menu').hidden = false;
        start.classList.add('menu');
        start.hidden = false;
    }

    function resume() {
        if (!away || !page.running) return;
        away = false;
        start.hidden = true;
        start.classList.remove('menu');
        document.getElementById('menu').hidden = true;
        document.getElementById('share').hidden = true;
        if (linkCode.matches(':popover-open')) linkCode.hidePopover();
        page.send({ type: 'away', away: false });
        page.setHidden(false);
        page.focus();
        arm();
    }

    // playSolo opens this page without its session, in its place: the same build alone
    function playSolo() {
        const url = new URL(location.href);
        const args = soloArguments(url.searchParams.getAll('arg'));
        url.searchParams.delete('arg');
        for (const arg of args) url.searchParams.append('arg', arg);
        url.hash = '';
        location.replace(url.href);
    }

    // forgetReset takes a reset off the address once the launch has read it, so neither
    // a later load nor a link shared from here resets again.
    function forgetReset() {
        const url = new URL(location.href);
        const args = url.searchParams.getAll('arg');
        if (!args.includes(RESET_ARG)) return;
        url.searchParams.delete('arg');
        for (const arg of args) if (arg !== RESET_ARG) url.searchParams.append('arg', arg);
        history.replaceState(history.state, '', url.href);
    }

    // gameOf is what tells one game's link from another's whatever route it takes: the
    // session id it ends with, its host where it names none; '' for no link.
    function gameOf(link) {
        try {
            const url = new URL(link);
            return url.pathname.split('/').filter(Boolean).pop() || url.host;
        } catch (err) {
            return '';
        }
    }

    // joinLink is the link this page's -join names, '' where it joins nothing or names
    // its place itself (-place).
    function joinLink() {
        if (launched.some(function(arg) { return (sessionFlag.exec(arg) || [])[1] === 'place'; })) return '';
        for (let i = 0; i < launched.length; i++) {
            const join = sessionFlag.exec(launched[i]);
            if (join && join[1] === 'join') return join[2] === undefined ? launched[i + 1] || '' : join[2];
        }
        return '';
    }

    // keptHere is each player's place this browser keeps in the game the page joins
    // that may still wait there: its document names that game's link (the place's
    // link, as its run wrote it) and was written inside the time a game keeps a place.
    // Read from storage alone, so nothing is dialed and nothing dropped to know.
    function keptHere() {
        const game = gameOf(joinLink());
        if (game === '' || !placeStore) return [];
        return placeNames().filter(function(name) {
            try {
                const entry = readPlace(name), place = JSON.parse(entry.doc);
                return !place.bot && gameOf(place.link || '') === game && Date.now() - entry.at < PLACE_WAITS_MS;
            } catch (err) {
                return false;
            }
        });
    }

    // offerIdentity shows the identity button once the program is loaded and held for
    // the start, where it has something to reset: a place kept in the game joined
    // that no open tab plays under. Once reset, a line in its place says what the
    // start then does.
    function offerIdentity() {
        const asks = function() { return ready && !tapped; };
        identityNote.hidden = !(asks() && fresh);
        identity.hidden = true;
        const kept = asks() && !fresh ? keptHere() : [];
        if (kept.length === 0) return;
        if (!locked) {   // each tab keeps its own, and holds what it keeps
            identity.hidden = false;
            return;
        }
        navigator.locks.query().then(function(state) {
            const held = state.held.map(function(lock) { return lock.name; });
            identity.hidden = !(asks() && !fresh && kept.some(function(name) { return !held.includes(PLACE_KEY + name); }));
        }, function() { /* not told: nothing is offered */ });
    }

    // askIdentity is the window the identity button opens: what a reset does, Cancel
    // and Reset, which Enter presses; a click outside it closes it, as Escape does.
    // Reset is the program's to carry out once it runs, which asks for it (onPlace).
    function askIdentity() {
        const d = openSheet('identity', ASK_TITLE);
        d.classList.add('ask');
        about(d, { description: ASK_TEXT }, '8px');
        sheetButtons(d, 'Reset', function() {
            fresh = true;
            d.close();
            offerIdentity();
        });
        d.showModal();
        d.querySelector('.go').focus();
    }

    // shareLink is the address that opens the same game as this page did: this
    // page's own, or SHARE_PAGE with this page's arguments
    function shareLink() {
        if (!SHARE_PAGE) return location.href.split('#')[0];
        const shared = new URL(SHARE_PAGE, location.href);
        for (const arg of new URLSearchParams(location.search).getAll('arg')) shared.searchParams.append('arg', arg);
        return shared.href;
    }

    // share copies that address as the press opens its code (popovertarget), and
    // nothing as the press closes it.
    let shareTimer = 0;
    function share() {
        if (linkCode.matches(':popover-open')) return;
        const done = document.getElementById('share-done');
        const say = function(text) {
            done.textContent = text;
            done.hidden = false;
            clearTimeout(shareTimer);
            shareTimer = setTimeout(function() { done.hidden = true; }, 1500);
        };
        if (!navigator.clipboard) {
            say('Copy needs a secure page');
            return;
        }
        navigator.clipboard.writeText(shareLink()).then(function() { say('Link copied'); },
            function() { say('Copy refused'); });
    }

    // drawCode draws link's QR code, qr's web/qr.js ahead of this script in
    // terminal.js: rows of dark runs in one path on a light quiet zone four modules
    // wide, the link under it as typed. False where qr makes none, past 213 bytes,
    // and the press copies alone.
    function drawCode(link) {
        const rows = typeof qr === 'object' ? qr.encode(link) : null;
        if (!rows) return false;
        let path = '';
        rows.forEach(function(row, y) {
            for (let x = 0; x < row.length; x++) {
                if (!row[x]) continue;
                const from = x;
                while (row[x + 1]) x++;
                path += 'M' + from + ' ' + y + 'h' + (x - from + 1) + 'v1H' + from + 'z';
            }
        });
        const svg = linkCode.querySelector('svg');
        const side = rows.length + 8;
        svg.setAttribute('viewBox', '-4 -4 ' + side + ' ' + side);
        svg.firstElementChild.setAttribute('d', path);
        let shown = link;
        try { shown = decodeURIComponent(link); } catch (e) { /* shown as it is */ }
        document.getElementById('share-link').textContent = shown;
        return true;
    }

    // === Configuration menu ===
    /* The run's menu, drawn here from its snapshot as Android's app draws it
       (doc/native-menu.md): a page is a heading whose rows open under it, each kind
       of row its own control, and a tap sends the run an op by the node's id. A
       snapshot rewrites the rows in place, so expansion, scroll and focus stay. A Go
       test holds this file to the run's contract: its node kinds, ops and field inputs. */
    const MENU_KINDS = ['group', 'toggle', 'choice', 'step', 'pick', 'action', 'form', 'info', 'separator'];
    const MENU_OPS = ['set', 'step', 'activate', 'submit', 'search', 'close'];
    const MENU_INPUTS = ['text', 'number', 'uri'];
    const config = document.getElementById('config');
    const configBody = document.getElementById('config-body');
    const configSearch = document.getElementById('config-search');
    const configStatus = document.getElementById('config-status');
    const expanded = new Set();   // the pages open, kept while the page lives
    const menuRows = new Map();   // the rows shown, by node id
    let menuJSON = '';            // the snapshot applied, which an expansion applies again
    let menuQuery = '';           // the search the run holds
    let sheet = null;             // the confirm, radio list or form up over the menu

    function menuOp(op, id, arg) {
        if (MENU_OPS.includes(op)) page.send({ type: 'menu', op: op, id: id || '', arg: arg || '' });
    }

    // applyMenu draws the menu as the run has it; an empty snapshot closes it
    function applyMenu(json) {
        if (!json) {
            closeMenu();
            return;
        }
        let snap;
        try {
            snap = JSON.parse(json);
        } catch (err) {
            console.error('vif: menu snapshot', err);
            return;
        }
        const fresh = json !== menuJSON;   // a push, not a group's redraw of the one held
        menuJSON = json;
        document.getElementById('config-title').textContent = snap.title || 'Menu';
        // The status line keeps its room while empty: a message coming or going would
        // move every row, the one under a finger included
        const line = snap.status;
        configStatus.textContent = line ? line.text : '';
        configStatus.className = line ? line.kind || '' : 'empty';
        const nodes = new Map();
        indexNodes(snap.nodes, nodes);
        const wanted = [];
        menuQuery = snap.query || '';
        if (menuQuery) {
            for (const f of snap.found || []) {
                const n = nodes.get(f.id);
                if (n) wanted.push({ node: n, label: f.label, depth: 1 });
            }
            if (!wanted.length) wanted.push({ node: { id: '#none', kind: 'info', label: 'Nothing matches' }, label: 'Nothing matches', depth: 1 });
        } else {
            walkNodes(snap.nodes, 0, wanted);
            // The run dropped the search, as Escape does: the field follows, unless it is being typed in
            if (configSearch.value && document.activeElement !== configSearch) configSearch.value = '';
        }
        reconcileRows(wanted);
        const form = snap.form || {};
        for (const row of menuRows.values()) row.error(row.id === form.id ? form.error : '');
        // A form whose submit succeeded and left the menu open: its sheet goes, its field
        // clears, once, as the push that says so arrives
        if (fresh && snap.done) {
            const done = menuRows.get(snap.done);
            if (done) done.cleared();
            if (sheet && sheet.id === snap.done) closeSheet();
        }
        if (sheet) {
            if (sheet.error) sheet.error.textContent = sheet.id === form.id ? form.error : '';
            const shown = nodes.get(sheet.id);
            if (sheet.fields && shown) sheet.fields.forEach(function(el, i) { offerTo(el, (shown.fields || [])[i]); });
            if (!nodes.has(sheet.id)) closeSheet();   // the row it was up for is gone: a bot that left
        }
        if (!config.open) {
            config.showModal();
            page.lost();
            page.send({ type: 'blur' });
        }
    }

    function indexNodes(nodes, into) {
        for (const n of nodes || []) {
            into.set(n.id, n);
            indexNodes(n.nodes, into);
        }
    }

    // walkNodes lists the rows to show: every page, the rows of the open ones, and a
    // section as a title over its own rows
    function walkNodes(nodes, depth, into) {
        for (const n of nodes || []) {
            into.push({ node: n, label: n.label, depth: depth });
            if (n.kind === 'group' && (depth > 0 || expanded.has(n.id))) walkNodes(n.nodes, depth + 1, into);
        }
    }

    // reconcileRows makes the rows shown the entries wanted, in order. The rows whose
    // node went, or changed kind or depth, go first, so a row that stands is never
    // moved, which would lose a press landing on it; a new one is inserted in place.
    function reconcileRows(wanted) {
        const want = new Map(wanted.map(function(e) { return [e.node.id, e]; }));
        for (const el of [...configBody.children]) {
            const row = menuRows.get(el.dataset.id), e = want.get(el.dataset.id);
            if (!row || !e || row.kind !== e.node.kind || row.depth !== e.depth) {
                menuRows.delete(el.dataset.id);
                el.remove();
            }
        }
        for (let i = 0; i < wanted.length; i++) {
            const e = wanted[i], id = e.node.id;
            let row = menuRows.get(id);
            if (!row) {
                row = makeRow(e);
                menuRows.set(id, row);
            }
            if (configBody.children[i] !== row.el) configBody.insertBefore(row.el, configBody.children[i] || null);
            row.update(e);
        }
    }

    // nodeOf is a node of the snapshot applied last, by id
    function nodeOf(id) {
        const nodes = new Map();
        try {
            indexNodes(JSON.parse(menuJSON).nodes, nodes);
        } catch (err) {
            return {};
        }
        return nodes.get(id) || {};
    }

    function span(cls, text) {
        const el = document.createElement('span');
        el.className = cls;
        if (text) el.textContent = text;
        return el;
    }

    /* makeRow builds a node's row: a label over its description, and the control its
       kind takes, which shows the snapshot's value and sends an op when touched. A
       page is a heading with a chevron that opens its rows under it; a section is
       a title. */
    function makeRow(e) {
        const n = e.node, kind = n.kind, depth = e.depth, id = n.id;
        const row = { id: id, kind: kind, depth: depth, choices: [], fields: [], disabled: false };
        const el = document.createElement('div');
        const page = kind === 'group' && depth === 0, section = kind === 'group' && depth > 0;
        el.className = 'row ' + (page ? 'page' : section ? 'section' : kind) + (depth > 0 ? ' in' : '');
        el.dataset.id = id;
        row.el = el;
        const text = span('text'), label = span('label'), detail = span('detail');
        text.append(label, detail);
        let value = null, control = null, trailing = null, field = null, error = null;
        const actable = function() {
            el.classList.add('act');
            el.tabIndex = 0;
            el.setAttribute('role', 'button');
            el.addEventListener('click', function(ev) {
                if (ev.target.closest('select, .field, .stepper')) return;
                row.act();
            });
        };
        if (page) {
            trailing = span('chevron');
            actable();
        }
        switch (kind) {
        case 'toggle':
            control = document.createElement('input');
            control.type = 'checkbox';
            control.className = 'switch';
            control.setAttribute('role', 'switch');
            control.tabIndex = -1;
            control.addEventListener('click', function(ev) { ev.preventDefault(); });   // controlled: the snapshot sets it
            actable();
            break;
        case 'choice':
            control = document.createElement('select');
            control.className = 'choice';
            control.addEventListener('change', function() {
                menuOp('set', id, control.value);
                control.value = nodeOf(id).value || '';
            });
            break;
        case 'step':
            value = span('value');
            el.tabIndex = 0;
            break;
        case 'pick':
            control = document.createElement('input');
            control.type = 'radio';
            control.className = 'radio';
            control.tabIndex = -1;
            control.addEventListener('click', function(ev) { ev.preventDefault(); });
            value = span('note');
            actable();
            break;
        case 'action':
            trailing = span('arrow', '›');
            actable();
            break;
        case 'form':
            row.fields = n.fields || [];
            if (row.fields.length === 1) {
                field = fieldFor(row.fields[0]);
                field.value = row.fields[0].value || '';
                field.placeholder = row.fields[0].label || '';
                field.setAttribute('enterkeyhint', 'go');
                field.addEventListener('keydown', function(ev) {
                    if (ev.key === 'Enter') {
                        ev.preventDefault();
                        menuOp('submit', id, JSON.stringify([field.value]));
                    }
                });
                error = span('error');
                text.insertBefore(field, detail);
                text.append(field.datalist);
                text.append(error);
            } else {
                el.classList.add('sheet');
                trailing = span('arrow', '›');
                actable();
            }
            break;
        default:
            break;
        }
        if (kind === 'pick') el.append(control);
        if (kind === 'separator') el.setAttribute('aria-hidden', 'true');   // a hairline, no text
        else el.append(text);
        if (kind === 'step') {
            el.append(stepper('−', -1), value, stepper('+', 1));
        } else {
            for (const w of [value, kind === 'pick' ? null : control, trailing]) {
                if (w) el.append(w);
            }
        }

        function stepper(sign, direction) {
            const b = document.createElement('button');
            b.type = 'button';
            b.className = 'stepper';
            b.textContent = sign;
            b.setAttribute('aria-label', direction < 0 ? 'Less' : 'More');
            b.addEventListener('click', function() { row.turn(direction); });
            return b;
        }

        // update rewrites the row from a snapshot's node; what was typed into a field stays
        row.update = function(entry) {
            const node = entry.node;
            label.textContent = entry.label;
            const reason = node.disabled || '', description = node.description || '';
            row.disabled = reason !== '';
            detail.textContent = row.disabled && description ? reason + '. ' + description : row.disabled ? reason : description;
            el.classList.toggle('off', row.disabled);
            row.choices = node.choices || [];
            const shown = node.value || '';
            switch (kind) {
            case 'separator':
                return;
            case 'group':
                if (trailing) {
                    const open = expanded.has(id);
                    trailing.textContent = open ? '▾' : '▸';
                    el.setAttribute('aria-expanded', open);
                }
                return;
            case 'toggle':
                control.checked = row.choices.length === 2 && shown === row.choices[1];
                control.disabled = row.disabled;
                break;
            case 'choice':
                while (control.options.length) control.remove(0);
                for (const c of row.choices) {
                    const o = document.createElement('option');
                    o.value = c;
                    o.textContent = c;
                    control.append(o);
                }
                control.value = shown;
                control.disabled = row.disabled;
                break;
            case 'step':
                value.textContent = shown;
                break;
            case 'pick':
                control.checked = !!node.marked;
                value.textContent = shown;
                break;
            default:
                break;
            }
            if (field) {
                field.disabled = row.disabled;
                offerTo(field, (node.fields || [])[0]);
            }
            let said = entry.label;
            if (shown && kind !== 'form') said += ', ' + shown;
            el.setAttribute('aria-label', row.disabled ? said + ', unavailable: ' + reason : said);
        };

        // cleared is a submit of this form succeeding: its field takes its default again
        row.cleared = function() {
            if (field) field.value = row.fields[0].value || '';
        };

        // error is what a submit of this form left, shown under its field
        row.error = function(message) {
            if (error) error.textContent = message || '';
        };

        // act is a tap on the row, or Enter on it
        row.act = function() {
            switch (kind) {
            case 'group':
                if (!expanded.delete(id)) expanded.add(id);
                applyMenu(menuJSON);
                break;
            case 'toggle':
                if (!row.disabled && row.choices.length === 2) menuOp('set', id, control.checked ? row.choices[0] : row.choices[1]);
                break;
            case 'pick':
                if (!row.disabled) menuOp('activate', id, '');
                break;
            case 'action':
                if (row.disabled) break;
                if (nodeOf(id).confirm) confirmSheet(id, entry());
                else menuOp('activate', id, '');
                break;
            case 'form':
                if (row.disabled) break;
                if (field) field.focus();
                else formSheet(id, nodeOf(id));
                break;
            default:
                break;
            }
        };

        // turn is h or l, or the steppers: a step moves, a toggle turns, a choice cycles
        row.turn = function(direction) {
            if (row.disabled) return;
            switch (kind) {
            case 'step':
                menuOp('step', id, direction > 0 ? '+1' : '-1');
                break;
            case 'toggle':
                if (row.choices.length === 2) menuOp('set', id, row.choices[direction > 0 ? 1 : 0]);
                break;
            case 'choice': {
                const i = row.choices.indexOf(nodeOf(id).value || '');
                if (row.choices.length) menuOp('set', id, row.choices[((i + direction) % row.choices.length + row.choices.length) % row.choices.length]);
                break;
            }
            case 'pick':
                row.act();
                break;
            default:
                break;
            }
        };

        function entry() { return { label: label.textContent, node: nodeOf(id) }; }
        return row;
    }

    // fieldFor is a field taking what its input names: numbers, an address or text
    // It drops down what its node lists, each name with its line (offerTo), as it is
    // typed in; the datalist goes into the document beside it.
    let listSeq = 0;
    function fieldFor(f) {
        const el = document.createElement('input');
        el.type = 'text';
        el.className = 'field';
        el.autocomplete = 'off';
        el.spellcheck = false;
        const kind = MENU_INPUTS.includes(f.input) ? f.input : 'text';
        el.inputMode = kind === 'number' ? 'numeric' : kind === 'uri' ? 'url' : 'text';
        el.datalist = document.createElement('datalist');
        el.datalist.id = 'config-list-' + (++listSeq);
        el.setAttribute('list', el.datalist.id);
        offerTo(el, f);
        return el;
    }

    // offerTo has a field's list hold the names its node offers; a list that arrives
    // after the field opened replaces the one it had
    function offerTo(el, f) {
        const options = (f && f.options) || [];
        const key = JSON.stringify(options);
        if (el.datalist.dataset.key === key) return;
        el.datalist.dataset.key = key;
        el.datalist.replaceChildren(...options.map(function(o) {
            const opt = document.createElement('option');
            opt.value = o.name;
            if (o.hint) opt.label = o.hint;
            return opt;
        }));
    }

    // openSheet opens the window the picker, the confirm and a form share, titled,
    // and returns it; closing it forgets it
    function openSheet(id, heading) {
        closeSheet();
        const d = document.createElement('dialog');
        d.className = 'sheet';
        const h = document.createElement('h2');
        h.textContent = heading;
        d.append(h);
        d.addEventListener('click', function(ev) { if (ev.target === d) d.close(); });   // the backdrop
        d.addEventListener('close', function() {
            if (sheet && sheet.el === d) sheet = null;
            d.remove();
            configBody.focus({ preventScroll: true });
        });
        document.body.append(d);
        sheet = { el: d, id: id, error: null };
        return d;
    }

    function closeSheet() {
        if (sheet && sheet.el.open) sheet.el.close();
        sheet = null;
    }

    function about(d, node, pad) {
        const p = document.createElement('p');
        p.className = 'about';
        p.textContent = node.description || '';
        if (pad) p.style.paddingBottom = pad;
        d.append(p);
    }

    // sheetButtons is Cancel beside the action named, the site's ring and fill
    function sheetButtons(d, action, onAction) {
        const row = document.createElement('div');
        row.className = 'actions';
        const cancel = button('Cancel', function() { d.close(); });
        const go = button(action, onAction);
        go.className = 'go';
        row.append(cancel, go);
        d.append(row);
    }

    // The question before a destructive action: its description, Cancel and the action
    function confirmSheet(id, e) {
        const d = openSheet(id, e.label);
        d.classList.add('ask');
        about(d, e.node, '8px');
        sheetButtons(d, e.label, function() {
            menuOp('activate', id, '');
            d.close();
        });
        d.showModal();
    }

    // The fields of a longer form, the focused one's help under it, the error above Submit
    function formSheet(id, node) {
        const d = openSheet(id, node.label || '');
        about(d, node);
        const inputs = [];
        for (const f of node.fields || []) {
            const name = span('name', f.label);
            const el = fieldFor(f);
            el.value = f.value || '';
            const help = document.createElement('p');
            help.className = 'help';
            help.textContent = f.help || '';
            help.hidden = true;
            el.addEventListener('focus', function() { help.hidden = !f.help; });
            el.addEventListener('blur', function() { help.hidden = true; });
            d.append(name, el, el.datalist, help);
            inputs.push(el);
        }
        const error = span('error');
        d.append(error);
        sheet.error = error;
        const submit = function() { menuOp('submit', id, JSON.stringify(inputs.map(function(i) { return i.value; }))); };
        for (let i = 0; i < inputs.length; i++) {
            inputs[i].setAttribute('enterkeyhint', i === inputs.length - 1 ? 'done' : 'next');
            inputs[i].addEventListener('keydown', function(ev) {
                if (ev.key !== 'Enter') return;
                ev.preventDefault();
                if (i < inputs.length - 1) inputs[i + 1].focus(); else submit();
            });
        }
        sheetButtons(d, 'Submit', submit);
        sheet.fields = inputs;
        menuOp('activate', id, '');   // opened: the run fetches what a field lists
        d.showModal();
        if (inputs.length) inputs[0].focus();
    }

    // back closes the innermost of confirm, picker and form, then clears a search, then sends close
    function back() {
        if (sheet) closeSheet();
        else if (configSearch.value || menuQuery) {
            configSearch.value = '';
            menuOp('search', '', '');
        } else {
            menuOp('close', '', '');
        }
    }

    // closeMenu is the run's word that the menu closed: the window goes, whatever is up
    // with it, and the keys go back to the game unless its player is away from it
    function closeMenu() {
        menuJSON = '';
        closeSheet();
        if (config.open) config.close();
        if (!away) page.focus();
    }

    function rowOf(el) {
        const r = el && el.closest ? el.closest('.row') : null;
        return r ? menuRows.get(r.dataset.id) : null;
    }

    function wireMenu() {
        document.getElementById('config-close').addEventListener('click', function() { menuOp('close', '', ''); });
        config.addEventListener('click', function(ev) { if (ev.target === config) back(); });   // the backdrop
        // Escape asks to close: Back's order instead. A browser may close the window
        // regardless, and the run is told then, so it never holds a menu nobody sees.
        config.addEventListener('cancel', function(ev) {
            ev.preventDefault();
            back();
        });
        // A held Escape acts once, as in the run: its repeats would close what its press
        // left open, the menu it opened or the one under a sheet it closed
        document.addEventListener('keydown', function(ev) {
            if (ev.key === 'Escape' && ev.repeat && (config.open || sheet)) ev.preventDefault();
        }, true);
        config.addEventListener('close', function() {
            if (menuJSON) {
                menuJSON = '';
                closeSheet();
                menuOp('close', '', '');
                page.focus();
            }
        });
        configSearch.addEventListener('input', function() { menuOp('search', '', configSearch.value); });
        configSearch.addEventListener('keydown', function(ev) {
            if (ev.key === 'Enter') {
                ev.preventDefault();
                configBody.focus({ preventScroll: true });   // the rows found stay; a soft keyboard drops
            }
        });
        /* Keys as in the terminal's menu, except in a field being typed in: j and k
           move, h and l turn the row focused, / finds the search field, q goes back,
           and Ctrl-G, F10 and F1 go to the run, which closes the menu or opens help. */
        config.addEventListener('keydown', function(ev) {
            const typing = ev.target.matches('input, select, textarea');
            const plain = !ev.ctrlKey && !ev.altKey && !ev.metaKey;
            if (ev.key === 'F10' || ev.key === 'F1' || (ev.ctrlKey && !ev.shiftKey && ev.key.toLowerCase() === 'g')) {
                page.send({ type: 'key', key: ev.key, mods: TerminalPage.mods(ev), code: ev.code, repeat: ev.repeat });
                ev.preventDefault();
                return;
            }
            if (typing || !plain) return;
            const row = rowOf(ev.target);
            switch (ev.key) {
            case 'q':
                back();
                break;
            case 'j':
                moveFocus(1);
                break;
            case 'k':
                moveFocus(-1);
                break;
            case 'h':
                if (row) row.turn(-1);
                break;
            case 'l':
                if (row) row.turn(1);
                break;
            case '/':
                configSearch.focus();
                break;
            case 'Enter':
            case ' ':
                if (row && ev.target.classList.contains('row')) row.act();
                else return;
                break;
            default:
                return;
            }
            ev.preventDefault();
        });
    }

    // moveFocus takes the focus to the next or previous focusable row
    function moveFocus(direction) {
        const rows = [...configBody.querySelectorAll('.row[tabindex="0"]')];
        if (!rows.length) return;
        const at = rows.indexOf(document.activeElement.closest && document.activeElement.closest('.row'));
        const next = at < 0 ? (direction > 0 ? 0 : rows.length - 1) : Math.min(rows.length - 1, Math.max(0, at + direction));
        rows[next].focus();
    }

    // === Entry Point ===
    /* The page opens on TerminalPage's screen, the program held for the start screen's
       press: what the program posts of its own, the mixer's sound and the menu, and
       the documents it keeps come back here. */
    document.addEventListener('DOMContentLoaded', function() {
        const loading = document.getElementById('loading');
        let argv;
        wireMenu();
        try {
            // Before the download, so a refused argument vector is not paid for with one
            argv = launchArguments();
            forgetReset();
        } catch (err) {
            console.error('vif: WASM load failed', err);
            showMessage(FAILED.load(err.message), true);
            return;
        }
        page = TerminalPage.open({
            container: document.getElementById('terminal'),
            canvas: document.getElementById('screen'),
            input: input,
            strip: document.getElementById('strip'),
            wasm: WASM_PATH,
            worker: WORKER_PATH,
            exec: EXEC_PATH,
            argv: argv,
            kept: Object.assign({ settings: keptSettings() }, keptBots()),
            features: ['menu', 'audio', 'fetch', 'sounds', 'place', 'settings', 'identity'],
            hold: true,
            cell: CELL,
            on: {
                progress: function(received, total) {
                    loading.textContent = 'Loading vif… ' + fmtProgress(received, total);
                },
                compiling: function() { loading.textContent = 'Compiling…'; },
                ready: function() {   // compiled and held for the start screen's tap
                    ready = true;
                    if (tapped) run();
                    else {
                        loading.textContent = PROMPT;
                        loading.classList.add('ask');
                        offerIdentity();
                    }
                },
                frame: function() {
                    loading.classList.add('hidden');   // compiled and drawing
                    if (!playing) {
                        playing = true;
                        if (navigator.userActivation && navigator.userActivation.isActive) arm();
                    }
                    if (!start.hidden && !away) start.hidden = true;
                },
                message: function(msg) {
                    if (msg.type === 'audio') onAudio(msg.data);
                    else if (msg.type === 'menu') applyMenu(msg.json);
                    else if (msg.type === 'fetch') showStep('fetch', fmtFetched(msg));
                    else if (msg.type === 'sounds') showStep('sounds', fmtSounds(msg));
                    else if (msg.type === 'place') onPlace(msg);
                    else if (msg.type === 'settings') onSettings(msg);
                },
                keep: function(name, text) {
                    if (name === 'settings') keepSettings(text);
                    else if (name.startsWith('bot/')) keepBot(name.slice(4), text);
                },
                gesture: arm,
                keyboard: keyboardShown,
                notice: notice,
                exit: function(code, reason) {
                    letSettingsGo();
                    showExit(code, reason);
                    closeAudio();
                },
                failed: function(reason, stage) {
                    letSettingsGo();
                    showMessage(FAILED[stage](reason), true);
                    if (stage === 'load') closeAudio();
                },
            },
        });
        wireStart();
        if (touch) wireStrip();
    });
})();
