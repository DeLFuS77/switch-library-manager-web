// The jukebox: the music of the games, read from their files by the server (web/jukebox.go).
// One of the files joined into resources/static/web.js by scripts/build-js.mjs, in the order of their names.

// The page of a game has a small player under its buttons: the first time, the server looks for
// the music of the game and makes the track it picks (a few seconds), then it comes from a cache.
// The track loops for as long as it plays; another one of the game can be chosen. The jukebox of
// the Library plays the games of a list one after another, full screen, with their covers: each
// track plays once through its loop and fades out (as the server made it), while the next game
// is being prepared.

const JUKEBOX_POLL_MS = 1500;

function jukeboxTime(seconds) {
	if (!Number.isFinite(seconds) || seconds < 0) {
		seconds = 0;
	}
	const s = Math.floor(seconds);
	return Math.floor(s / 60) + ':' + String(s % 60).padStart(2, '0');
}

function jukeboxReducedMotion() {
	return window.matchMedia('(prefers-reduced-motion: reduce)').matches;
}

// jukeboxState asks the server what it knows of a game; start makes it look for the music.
async function jukeboxState(id, start = true) {
	const response = await fetch('/api/jukebox/' + encodeURIComponent(id) + (start ? '' : '?start=0'), { headers: { Accept: 'application/json' } });
	if (!response.ok) {
		throw new Error(response.statusText);
	}
	return response.json();
}

// jukeboxWait asks again while the music is being made; it gives the last state, or null when
// stopped.
async function jukeboxWait(id, stopped, onState) {
	let state = await jukeboxState(id, true);
	while (state.status === 'working' || state.status === 'idle') {
		onState?.(state);
		await new Promise(resolve => setTimeout(resolve, JUKEBOX_POLL_MS));
		if (stopped()) {
			return null;
		}
		state = await jukeboxState(id, true);
	}
	return stopped() ? null : state;
}

async function jukeboxChoose(id, track) {
	const response = await fetch('/api/jukebox/choose', {
		method: 'POST',
		headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
		body: JSON.stringify({ titleId: id, track }),
	});
	if (!response.ok) {
		throw new Error(response.status === 403 ? t('You cannot change this.') : response.statusText);
	}
	return response.json();
}

// the words that tell what a track is, for the ⓘ of the player
function jukeboxFormatText(state) {
	const track = state.track;
	const format = state.format || {};
	const parts = [];
	if (format.kind) {
		parts.push(t('Format: %v (%v).', format.kind, format.codec || '?'));
	}
	if (track?.file) {
		parts.push(t('From the file %v of the game.', track.file));
	}
	parts.push(track?.loop ? t('It has a loop: here it plays again and again.') : t('It has no loop: here it starts again at the end.'));
	parts.push(state.picked ? t('Chosen by you for this game.') : t('Picked by its name, its loop and its length.'));
	return parts.join(' ');
}

// jukeboxLoop keeps a track of an <audio> in its loop: past the end of the loop it goes back to
// its start, by as much as it went past (the track goes on a few seconds after the loop, as the
// server made it, so the jump is not heard).
function jukeboxLoop(audio, getTrack, forever, onFrame) {
	let frame = 0;
	const step = () => {
		const track = getTrack();
		if (forever() && track?.loop && track.loopEnd > track.loopStart && audio.currentTime >= track.loopEnd) {
			audio.currentTime = track.loopStart + (audio.currentTime - track.loopEnd);
		}
		onFrame?.();
		frame = audio.paused ? 0 : requestAnimationFrame(step);
	};
	audio.addEventListener('play', () => {
		cancelAnimationFrame(frame);
		frame = requestAnimationFrame(step);
	});
	audio.addEventListener('pause', () => {
		cancelAnimationFrame(frame);
		onFrame?.();
	});
	audio.addEventListener('seeked', () => onFrame?.());
	audio.addEventListener('loadedmetadata', () => onFrame?.());
}

// jukeboxPaintBar shows where a track is, and its loop, in a bar
function jukeboxPaintBar(fill, loopBar, track, time, length) {
	const total = length || track?.seconds || 0;
	fill.style.width = total > 0 ? Math.min(100, time / total * 100) + '%' : '0';
	if (track?.loop && total > 0) {
		loopBar.hidden = false;
		loopBar.style.left = (track.loopStart / total * 100) + '%';
		loopBar.style.width = ((track.loopEnd - track.loopStart) / total * 100) + '%';
	} else {
		loopBar.hidden = true;
	}
}

function initJukeboxTitle() {
	const panel = document.querySelector('[data-jukebox-panel]');
	const open = document.querySelector('[data-jukebox-open]');
	if (!panel || !open) {
		return;
	}
	const id = panel.dataset.jukeboxPanel;
	const working = panel.querySelector('[data-jukebox-working]');
	const none = panel.querySelector('[data-jukebox-none]');
	const mini = panel.querySelector('[data-jukebox-mini]');
	const audio = panel.querySelector('[data-jukebox-mini-audio]');
	const play = panel.querySelector('[data-jukebox-mini-play]');
	const list = panel.querySelector('[data-jukebox-tracks]');
	const choose = panel.querySelector('[data-jukebox-choose]');
	const fill = panel.querySelector('[data-jukebox-mini-fill]');
	const loopBar = panel.querySelector('[data-jukebox-mini-loopbar]');
	const time = panel.querySelector('[data-jukebox-mini-time]');
	const bar = panel.querySelector('[data-jukebox-mini-bar]');
	let state = null;
	let busy = false;

	const showOnly = element => {
		[working, none, mini].forEach(e => {
			e.hidden = e !== element;
		});
	};
	const paint = () => {
		const track = state?.track;
		jukeboxPaintBar(fill, loopBar, track, audio.currentTime, track?.seconds || audio.duration);
		time.textContent = jukeboxTime(audio.currentTime) + ' / ' + jukeboxTime(track?.seconds || audio.duration);
		const playing = !audio.paused;
		mini.classList.toggle('is-playing', playing);
		play.querySelector('.bi').className = 'bi ' + (playing ? 'bi-pause-fill' : 'bi-play-fill');
		open.classList.toggle('is-on', playing);
	};
	jukeboxLoop(audio, () => state?.track, () => true, paint);
	audio.addEventListener('ended', () => {
		// a track without loop starts again
		audio.currentTime = 0;
		audio.play().catch(() => paint());
	});

	const renderTracks = () => {
		list.replaceChildren();
		const best = Math.max(1, ...(state?.tracks || []).map(track => track.score));
		(state?.tracks || []).slice(0, 10).forEach((track, i) => {
			const item = document.createElement('li');
			const button = document.createElement('button');
			button.type = 'button';
			button.className = 'jukebox-track-row' + (track.id === state.chosen ? ' is-chosen' : '');
			button.setAttribute('aria-pressed', String(track.id === state.chosen));
			button.innerHTML = '<span class="jukebox-star bi" aria-hidden="true"></span><span class="jukebox-no"></span><span class="jukebox-tn"></span><span class="jukebox-chip jukebox-chip-loop" hidden><span class="bi bi-repeat" aria-hidden="true"></span></span><span class="jukebox-score" aria-hidden="true"><b></b></span><span class="jukebox-d"></span>';
			button.querySelector('.jukebox-star').classList.add(track.id === state.chosen ? 'bi-star-fill' : 'bi-star');
			button.querySelector('.jukebox-no').textContent = i + 1;
			button.querySelector('.jukebox-tn').textContent = track.name;
			button.querySelector('.jukebox-chip').hidden = !track.loop;
			button.querySelector('.jukebox-score b').style.width = Math.max(4, Math.min(100, track.score / best * 100)) + '%';
			button.querySelector('.jukebox-d').textContent = jukeboxTime(track.seconds);
			button.title = track.file;
			button.addEventListener('click', () => chooseTrack(track.id));
			item.append(button);
			list.append(item);
		});
	};

	const show = (next, autoplay) => {
		state = next;
		if (state.status === 'ready') {
			showOnly(mini);
			panel.querySelector('[data-jukebox-mini-track]').textContent = state.track.name;
			panel.querySelector('[data-jukebox-mini-loop]').hidden = !state.track.loop;
			panel.querySelector('[data-jukebox-mini-which]').textContent = state.picked ? t('Chosen track') : t('Main track');
			panel.querySelector('[data-jukebox-format]').textContent = jukeboxFormatText(state);
			choose.hidden = (state.tracks || []).length < 2;
			open.querySelector('[data-jukebox-open-label]').textContent = t('Soundtrack');
			if (!audio.src.endsWith(state.audio)) {
				audio.src = state.audio;
			}
			renderTracks();
			if (autoplay) {
				audio.play().catch(() => paint());
			}
			paint();
			return;
		}
		const text = panel.querySelector('[data-jukebox-none-text]');
		const help = panel.querySelector('[data-jukebox-none-help]');
		if (state.status === 'off') {
			text.textContent = t('The jukebox is not available');
			help.textContent = t('It needs vgmstream-cli next to SLMW, and prod.keys, to read the music of the games.');
		} else if (state.status === 'error') {
			text.textContent = t('The music of this game could not be read');
			help.textContent = state.error || '';
		}
		showOnly(none);
	};

	const load = async autoplay => {
		if (busy) {
			return;
		}
		busy = true;
		try {
			showOnly(working);
			const next = await jukeboxWait(id, () => false);
			show(next, autoplay);
		} catch (error) {
			showToast('alert-danger', 'bi-exclamation-triangle', t('Error!'), error.message);
			panel.hidden = true;
			open.setAttribute('aria-expanded', 'false');
		} finally {
			busy = false;
		}
	};

	const chooseTrack = async track => {
		if (busy || track === state?.chosen) {
			return;
		}
		busy = true;
		audio.pause();
		try {
			showOnly(working);
			const next = await jukeboxChoose(id, track);
			busy = false;
			if (next.status === 'ready') {
				show(next, true);
			} else {
				await load(true);
			}
		} catch (error) {
			busy = false;
			showToast('alert-danger', 'bi-exclamation-triangle', t('Error!'), error.message);
			if (state) {
				show(state, false);
			}
		}
	};

	open.addEventListener('click', () => {
		if (panel.hidden) {
			panel.hidden = false;
			open.setAttribute('aria-expanded', 'true');
			if (!state) {
				load(true);
			} else if (state.status === 'ready') {
				audio.play().catch(() => paint());
			}
			return;
		}
		if (state?.status === 'ready' && audio.paused) {
			audio.play().catch(() => paint());
			return;
		}
		audio.pause();
		panel.hidden = true;
		open.setAttribute('aria-expanded', 'false');
	});
	play.addEventListener('click', () => {
		if (audio.paused) {
			audio.play().catch(() => paint());
		} else {
			audio.pause();
		}
	});
	choose.addEventListener('click', () => {
		list.hidden = !list.hidden;
		choose.setAttribute('aria-expanded', String(!list.hidden));
	});
	bar.addEventListener('click', event => {
		const length = state?.track?.seconds || audio.duration;
		if (!length) {
			return;
		}
		const rect = bar.getBoundingClientRect();
		audio.currentTime = Math.max(0, Math.min(1, (event.clientX - rect.left) / rect.width)) * length;
	});
}

function initJukeboxPage() {
	const page = document.querySelector('[data-jukebox]');
	if (!page) {
		return;
	}
	let games = [];
	try {
		games = JSON.parse(document.getElementById('jukeboxGames')?.textContent || '[]') || [];
	} catch (e) {
		games = [];
	}
	document.documentElement.classList.add('jukebox-open');
	const toastBox = page.querySelector('[data-jukebox-toast]');
	let toastTimer = 0;
	const toast = text => {
		toastBox.textContent = text;
		toastBox.classList.add('show');
		clearTimeout(toastTimer);
		toastTimer = setTimeout(() => toastBox.classList.remove('show'), 2200);
	};
	const exit = () => {
		window.location.href = page.dataset.back || '/index.html';
	};
	page.querySelector('[data-jukebox-exit]').addEventListener('click', event => {
		event.preventDefault();
		exit();
	});
	if (!games.length) {
		document.addEventListener('keydown', event => {
			if (event.key === 'Escape') {
				exit();
			}
		});
		return;
	}

	const audio = page.querySelector('[data-jukebox-audio]');
	const cover = page.querySelector('[data-jukebox-cover]');
	const img = page.querySelector('[data-jukebox-img]');
	const bg = page.querySelector('[data-jukebox-bg]');
	const name = page.querySelector('[data-jukebox-name]');
	const trackName = page.querySelector('[data-jukebox-track]');
	const loopChip = page.querySelector('[data-jukebox-loop]');
	const fill = page.querySelector('[data-jukebox-fill]');
	const loopBar = page.querySelector('[data-jukebox-loopbar]');
	const timeNow = page.querySelector('[data-jukebox-time]');
	const timeAll = page.querySelector('[data-jukebox-duration]');
	const playButton = page.querySelector('[data-jukebox-play]');
	const playIcon = page.querySelector('[data-jukebox-play-icon]');
	const shuffleButton = page.querySelector('[data-jukebox-shuffle]');
	const keep = page.querySelector('[data-jukebox-keep]');
	const queue = page.querySelector('[data-jukebox-queue]');
	const bar = page.querySelector('[data-jukebox-bar]');
	const viz = page.querySelector('[data-jukebox-viz]');

	const states = new Map(); // the state of each game the server told
	let shuffle = true;
	let order = [];
	let current = 0;
	let track = null;
	let wanted = true; // the user wants it to play
	let ticket = 0; // the game shown; a new one stops what was asked for the one before
	let skipped = 0;
	let preparing = null;

	const shuffled = () => {
		const indexes = games.map((_, i) => i);
		if (shuffle) {
			for (let i = indexes.length - 1; i > 0; i--) {
				const j = Math.floor(Math.random() * (i + 1));
				[indexes[i], indexes[j]] = [indexes[j], indexes[i]];
			}
		}
		return indexes;
	};
	const gameAt = k => games[order[((k % order.length) + order.length) % order.length]];
	const coverOf = game => game.cover || '/resources/static/noimage.png';

	const paint = () => {
		const length = track?.seconds || audio.duration || 0;
		jukeboxPaintBar(fill, loopBar, track, audio.currentTime, length);
		timeNow.textContent = jukeboxTime(audio.currentTime);
		timeAll.textContent = jukeboxTime(length);
		const playing = !audio.paused;
		page.classList.toggle('is-playing', playing);
		playIcon.className = 'bi ' + (playing ? 'bi-pause-fill' : 'bi-play-fill');
		paintViz();
	};

	// the bars move with the music; without motion they stay still
	let analyser = null;
	let levels = null;
	const bars = [];
	for (let i = 0; i < 48; i++) {
		const b = document.createElement('i');
		viz.append(b);
		bars.push(b);
	}
	const startViz = () => {
		if (analyser || jukeboxReducedMotion()) {
			return;
		}
		try {
			const context = new (window.AudioContext || window.webkitAudioContext)();
			const source = context.createMediaElementSource(audio);
			analyser = context.createAnalyser();
			analyser.fftSize = 128;
			source.connect(analyser);
			analyser.connect(context.destination);
			levels = new Uint8Array(analyser.frequencyBinCount);
			audio.addEventListener('play', () => context.resume());
		} catch (e) {
			analyser = null;
		}
	};
	const paintViz = () => {
		if (!analyser || audio.paused) {
			bars.forEach(b => {
				b.style.height = '6px';
			});
			return;
		}
		analyser.getByteFrequencyData(levels);
		bars.forEach((b, i) => {
			b.style.height = (6 + levels[Math.min(levels.length - 1, Math.floor(i * levels.length / bars.length))] / 255 * 84) + 'px';
		});
	};
	jukeboxLoop(audio, () => track, () => false, paint);

	const renderQueue = () => {
		queue.replaceChildren();
		const count = Math.min(10, order.length - 1);
		for (let k = 1; k <= count; k++) {
			const game = gameAt(current + k);
			const state = states.get(game.id);
			const item = document.createElement('button');
			item.type = 'button';
			item.className = 'jukebox-q';
			if (state?.status === 'ready') {
				item.classList.add('is-ready');
			} else if (k === 1 || state?.status === 'working') {
				item.classList.add('is-prep');
			} else if (state && state.status !== 'idle') {
				item.classList.add('is-mute');
			}
			item.title = game.name;
			item.setAttribute('aria-label', game.name);
			const image = document.createElement('img');
			image.alt = '';
			image.loading = 'lazy';
			image.src = coverOf(game);
			item.append(image);
			item.addEventListener('click', () => go(k));
			queue.append(item);
		}
	};

	// prepare makes the server get the music of the next game ready while this one plays
	const prepare = () => {
		const mine = ticket;
		for (let k = 1; k < Math.min(order.length, 6); k++) {
			const game = gameAt(current + k);
			const state = states.get(game.id);
			if (state && state.status !== 'working' && state.status !== 'idle') {
				continue;
			}
			if (preparing === game.id) {
				return;
			}
			preparing = game.id;
			jukeboxWait(game.id, () => mine !== ticket, s => states.set(game.id, s)).then(state => {
				if (state) {
					states.set(game.id, state);
				}
				preparing = null;
				renderQueue();
				if (mine === ticket) {
					prepare();
				}
			}).catch(() => {
				preparing = null;
			});
			return;
		}
	};

	const show = async (k, animate) => {
		current = k;
		const mine = ++ticket;
		preparing = null;
		const game = gameAt(k);
		audio.pause();
		track = null;
		const apply = () => {
			img.src = coverOf(game);
			bg.style.backgroundImage = 'url("' + coverOf(game).replace(/"/g, '%22') + '")';
			name.textContent = game.name;
			document.title = game.name + ' - ' + t('Jukebox');
			// the track may be known already (from the cache), before the cover has turned
			trackName.textContent = track ? track.name : t('Preparing the music…');
			loopChip.hidden = !track?.loop;
			keep.classList.remove('is-on');
			cover.classList.remove('is-swap');
			renderQueue();
			paint();
		};
		if (animate && !jukeboxReducedMotion()) {
			cover.classList.add('is-swap');
			setTimeout(() => {
				if (mine === ticket) {
					apply();
				}
			}, 320);
		} else {
			apply();
		}
		let state;
		try {
			state = await jukeboxWait(game.id, () => mine !== ticket, s => states.set(game.id, s));
		} catch (error) {
			state = { status: 'error', error: error.message };
		}
		if (!state || mine !== ticket) {
			return;
		}
		states.set(game.id, state);
		if (state.status !== 'ready') {
			if (state.status === 'off') {
				trackName.textContent = t('The jukebox is not available');
				toast(t('It needs vgmstream-cli next to SLMW, and prod.keys, to read the music of the games.'));
				return;
			}
			skipped++;
			if (skipped >= order.length) {
				trackName.textContent = t('No music we can read in these games');
				return;
			}
			toast(t('No music we can read in this game: next one'));
			setTimeout(() => {
				if (mine === ticket) {
					go(1, true);
				}
			}, 1200);
			return;
		}
		skipped = 0;
		track = state.track;
		trackName.textContent = track.name;
		loopChip.hidden = !track.loop;
		audio.src = state.audio;
		renderQueue();
		if (wanted) {
			startViz();
			audio.play().catch(() => {
				wanted = false;
				paint();
				toast(t('Press play to start'));
			});
		}
		paint();
		prepare();
	};

	const go = (delta, keepSkipping) => {
		if (!keepSkipping) {
			skipped = 0;
		}
		show(current + delta, true);
	};

	audio.addEventListener('ended', () => go(1, true));
	playButton.addEventListener('click', () => {
		if (audio.paused) {
			wanted = true;
			startViz();
			if (track) {
				audio.play().catch(() => paint());
			}
		} else {
			wanted = false;
			audio.pause();
		}
	});
	page.querySelector('[data-jukebox-next]').addEventListener('click', () => go(1));
	page.querySelector('[data-jukebox-prev]').addEventListener('click', () => go(-1));
	shuffleButton.addEventListener('click', () => {
		shuffle = !shuffle;
		shuffleButton.classList.toggle('is-on', shuffle);
		shuffleButton.setAttribute('aria-pressed', String(shuffle));
		// the game playing stays; the others follow it in the new order
		const playingIndex = order[((current % order.length) + order.length) % order.length];
		order = shuffled();
		const at = order.indexOf(playingIndex);
		order.splice(at, 1);
		order.unshift(playingIndex);
		current = 0;
		renderQueue();
		prepare();
		toast(shuffle ? t('Shuffle on') : t('In the order of the list'));
	});
	keep.addEventListener('click', async () => {
		const game = gameAt(current);
		if (!track) {
			return;
		}
		try {
			await jukeboxChoose(game.id, track.id);
			keep.classList.add('is-on');
			toast(t('This track will play for this game from now on'));
		} catch (error) {
			toast(error.message);
		}
	});
	bar.addEventListener('click', event => {
		const length = track?.seconds || audio.duration;
		if (!length) {
			return;
		}
		const rect = bar.getBoundingClientRect();
		audio.currentTime = Math.max(0, Math.min(1, (event.clientX - rect.left) / rect.width)) * length;
	});
	document.addEventListener('keydown', event => {
		if (event.altKey || event.ctrlKey || event.metaKey || event.target.closest('input, textarea, select')) {
			return;
		}
		if (event.key === 'Escape') {
			exit();
		} else if (event.key === ' ' && !event.target.closest('button, a')) {
			event.preventDefault();
			playButton.click();
		} else if (event.key === 'ArrowRight') {
			go(1);
		} else if (event.key === 'ArrowLeft') {
			go(-1);
		}
	});

	order = shuffled();
	show(0, false);
	playButton.focus();
}

function initJukebox() {
	initJukeboxTitle();
	initJukeboxPage();
}
