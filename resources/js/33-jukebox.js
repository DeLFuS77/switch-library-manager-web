// The jukebox: the music of the games, read from their files by the server (web/jukebox.go).
// One of the files joined into resources/static/web.js by scripts/build-js.mjs, in the order of their names.

// The page of a game lists its songs: the first time, the server looks for the music of the game
// and makes its main track (a few seconds); each other song is made the first time it plays, then
// it comes from a cache. The songs play one after another, each twice through its loop; ⟲ keeps
// one song looping. The ♥ marks a song as a favorite of the user. The jukebox plays the games of a
// list full screen, with their covers: one, three or all the songs of each game, or only the
// favorites, while the next one is being prepared.

const JUKEBOX_POLL_MS = 1500;
const JUKEBOX_POLL_FIRST_MS = 400;
const JUKEBOX_PER_KEY = 'slmw-jukebox-per';
const JUKEBOX_LIBRARY_KEY = 'slmw-jukebox-library';
// how many times a song goes back to the start of its loop before the next one: twice through it
const JUKEBOX_LOOP_JUMPS = 1;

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

// jukeboxState asks the server what it knows of a track of a game (-1: the one it plays first);
// start makes it prepare the track.
async function jukeboxState(id, track = -1, start = true) {
	const query = new URLSearchParams();
	if (track >= 0) {
		query.set('t', track);
	}
	if (!start) {
		query.set('start', '0');
	}
	const search = query.toString();
	const response = await fetch('/api/jukebox/' + encodeURIComponent(id) + (search ? '?' + search : ''), { headers: { Accept: 'application/json' } });
	if (!response.ok) {
		throw new Error(response.statusText);
	}
	return response.json();
}

// jukeboxWait asks again while the track is being made; it gives the last state, or null when
// stopped.
async function jukeboxWait(id, track, stopped, onState) {
	let state = await jukeboxState(id, track, true);
	// a song of a game looked at already takes a second or two: asked often at first
	for (let asked = 0; state.status === 'working' || state.status === 'idle'; asked++) {
		onState?.(state);
		await new Promise(resolve => setTimeout(resolve, asked < 6 ? JUKEBOX_POLL_FIRST_MS : JUKEBOX_POLL_MS));
		if (stopped()) {
			return null;
		}
		state = await jukeboxState(id, track, true);
	}
	return stopped() ? null : state;
}

// jukeboxFavorite marks a song as a favorite of the user, or not; it gives how many they have.
async function jukeboxFavorite(id, track, on) {
	const response = await fetch('/api/jukebox/favorite', {
		method: 'POST',
		headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
		body: JSON.stringify({ titleId: id, track, on }),
	});
	if (!response.ok) {
		throw new Error(response.statusText);
	}
	return response.json();
}

// jukeboxPaintHeart shows whether a song is a favorite on a ♥ button
function jukeboxPaintHeart(button, on) {
	button.classList.toggle('is-on', on);
	button.setAttribute('aria-pressed', String(on));
	button.querySelector('.bi').className = 'bi ' + (on ? 'bi-heart-fill' : 'bi-heart');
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
	parts.push(t('Each song loops twice and then the next one plays. Turn on ⟲ to keep one song looping.'));
	return parts.join(' ');
}

// jukeboxLoop keeps a track of an <audio> in its loop: past the end of the loop it goes back to
// its start, by as much as it went past, while jump() lets it (the track goes on a few seconds
// after the loop and fades out, as the server made it, so the jump is not heard).
function jukeboxLoop(audio, getTrack, jump, onFrame) {
	let frame = 0;
	const step = () => {
		const track = getTrack();
		if (track?.loop && track.loopEnd > track.loopStart && audio.currentTime >= track.loopEnd && jump()) {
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

// jukeboxSeek moves a track to where a bar was clicked
function jukeboxSeek(bar, audio, track, event) {
	const length = track?.seconds || audio.duration;
	if (!length) {
		return;
	}
	const rect = bar.getBoundingClientRect();
	audio.currentTime = Math.max(0, Math.min(1, (event.clientX - rect.left) / rect.width)) * length;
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
	const songList = panel.querySelector('[data-jukebox-tracks]');
	const soundList = panel.querySelector('[data-jukebox-sound-list]');
	const soundsButton = panel.querySelector('[data-jukebox-sounds]');
	const repeat = panel.querySelector('[data-jukebox-repeat]');
	const heart = panel.querySelector('[data-jukebox-mini-heart]');
	const which = panel.querySelector('[data-jukebox-mini-which]');
	const fill = panel.querySelector('[data-jukebox-mini-fill]');
	const loopBar = panel.querySelector('[data-jukebox-mini-loopbar]');
	const time = panel.querySelector('[data-jukebox-mini-time]');
	const bar = panel.querySelector('[data-jukebox-mini-bar]');
	let lists = { songs: [], sounds: [] };
	let playing = null; // { list, index, state }: the track in the player
	let preparing = null; // the track being prepared, to show it on its row
	let loaded = false;
	let busy = false;
	let ticket = 0;
	let jumps = 0;
	let repeatOne = false;

	const showOnly = element => {
		[working, none, mini].forEach(e => {
			e.hidden = e !== element;
		});
	};
	const trackOf = () => playing?.state.track;
	const rows = () => panel.querySelectorAll('.jukebox-track-row');
	const paint = () => {
		const track = trackOf();
		jukeboxPaintBar(fill, loopBar, track, audio.currentTime, track?.seconds || audio.duration);
		time.textContent = jukeboxTime(audio.currentTime) + ' / ' + jukeboxTime(track?.seconds || audio.duration);
		const on = !audio.paused;
		mini.classList.toggle('is-playing', on);
		play.querySelector('.bi').className = 'bi ' + (on ? 'bi-pause-fill' : 'bi-play-fill');
		open.classList.toggle('is-on', on);
		rows().forEach(row => {
			const now = playing && row.dataset.list === playing.list && Number(row.dataset.index) === playing.index;
			row.classList.toggle('is-now', now);
			row.classList.toggle('is-prep', preparing !== null && row.dataset.list === preparing.list && Number(row.dataset.index) === preparing.index);
			const icon = row.querySelector('.jukebox-row-play .bi');
			icon.className = 'bi ' + (now && on ? 'bi-pause-fill' : 'bi-play-fill');
		});
	};
	jukeboxLoop(audio, trackOf, () => {
		if (repeatOne) {
			return true;
		}
		if (jumps > 0) {
			jumps--;
			return true;
		}
		return false;
	}, paint);

	const row = (list, track, index) => {
		const item = document.createElement('li');
		item.className = 'jukebox-track-row';
		item.dataset.list = list;
		item.dataset.index = index;
		item.innerHTML = '<button type="button" class="jukebox-row-play"><span class="bi bi-play-fill" aria-hidden="true"></span><span class="visually-hidden"></span></button>' +
			'<span class="jukebox-no"></span><span class="jukebox-ready" aria-hidden="true"></span><span class="jukebox-tn"></span>' +
			'<span class="jukebox-main" hidden><span class="bi bi-star-fill" aria-hidden="true"></span> </span>' +
			'<span class="jukebox-chip jukebox-chip-loop" hidden><span class="bi bi-repeat" aria-hidden="true"></span><span class="visually-hidden"></span></span>' +
			'<button type="button" class="jukebox-icon-btn jukebox-fav"><span class="bi bi-heart" aria-hidden="true"></span><span class="visually-hidden"></span></button>' +
			'<span class="jukebox-d"></span>';
		const playButton = item.querySelector('.jukebox-row-play');
		playButton.querySelector('.visually-hidden').textContent = t('Play %v', track.name);
		item.querySelector('.jukebox-no').textContent = index + 1;
		const ready = item.querySelector('.jukebox-ready');
		ready.classList.toggle('is-ready', !!track.ready);
		ready.title = track.ready ? t('Ready') : t('Prepared when it plays');
		item.querySelector('.jukebox-tn').textContent = track.name;
		item.querySelector('.jukebox-tn').title = track.file;
		const main = item.querySelector('.jukebox-main');
		main.hidden = !track.main;
		main.append(t('main'));
		const loop = item.querySelector('.jukebox-chip-loop');
		loop.hidden = !track.loop;
		loop.querySelector('.visually-hidden').textContent = t('loop');
		const fav = item.querySelector('.jukebox-fav');
		fav.title = t('Favorite song');
		fav.querySelector('.visually-hidden').textContent = t('Favorite song');
		jukeboxPaintHeart(fav, !!track.favorite);
		item.querySelector('.jukebox-d').textContent = jukeboxTime(track.seconds);
		playButton.addEventListener('click', () => {
			if (playing && playing.list === list && playing.index === index) {
				play.click();
			} else {
				playAt(list, index, true);
			}
		});
		fav.addEventListener('click', () => toggleFavorite(track));
		return item;
	};
	const renderLists = () => {
		songList.replaceChildren(...lists.songs.map((track, i) => row('songs', track, i)));
		soundList.replaceChildren(...lists.sounds.map((track, i) => row('sounds', track, i)));
		songList.hidden = !lists.songs.length;
		soundsButton.hidden = !lists.sounds.length;
		soundsButton.textContent = soundList.hidden ? t('Show %v short sounds', lists.sounds.length) : t('Hide the short sounds');
		paint();
	};
	const paintMini = () => {
		const state = playing.state;
		panel.querySelector('[data-jukebox-mini-track]').textContent = state.track.name;
		panel.querySelector('[data-jukebox-mini-loop]').hidden = !state.track.loop;
		const list = lists[playing.list];
		which.textContent = repeatOne ? t('Track %v of %v · loops this one', playing.index + 1, list.length) : t('Track %v of %v · plays them in order', playing.index + 1, list.length);
		panel.querySelector('[data-jukebox-format]').textContent = jukeboxFormatText(state);
		jukeboxPaintHeart(heart, !!state.track.favorite);
		// the row of the song in view, inside its list only: the page stays where it is
		const box = playing.list === 'songs' ? songList : soundList;
		const at = box.children[playing.index];
		if (at && !box.hidden) {
			if (at.offsetTop < box.scrollTop) {
				box.scrollTop = at.offsetTop;
			} else if (at.offsetTop + at.offsetHeight > box.scrollTop + box.clientHeight) {
				box.scrollTop = at.offsetTop + at.offsetHeight - box.clientHeight;
			}
		}
	};
	// the songs and sounds the server told, keeping what this page knows of the favorites
	const takeLists = state => {
		lists = { songs: state.songs || [], sounds: state.sounds || [] };
		renderLists();
	};
	const markReady = track => {
		[...lists.songs, ...lists.sounds].forEach(item => {
			if (item.id === track.id) {
				item.ready = true;
			}
		});
		const at = [...rows()].find(r => lists[r.dataset.list][Number(r.dataset.index)]?.id === track.id);
		at?.querySelector('.jukebox-ready').classList.add('is-ready');
	};

	// prepareNext makes the server get the next song ready while this one plays
	const prepareNext = () => {
		const list = lists[playing.list];
		const next = list[playing.index + 1];
		if (next && !next.ready) {
			jukeboxState(id, next.id, true).catch(() => {});
		}
	};

	const playAt = async (list, index, autoplay) => {
		const track = lists[list][index];
		if (!track) {
			return;
		}
		const mine = ++ticket;
		audio.pause();
		preparing = { list, index };
		paint();
		let state;
		try {
			state = await jukeboxWait(id, track.id, () => mine !== ticket);
		} catch (error) {
			state = { status: 'error', error: error.message };
		}
		if (!state || mine !== ticket) {
			return;
		}
		preparing = null;
		if (state.status !== 'ready') {
			paint();
			showFailure(t('The music of this game could not be read'), state.error || '', () => playAt(list, index, autoplay));
			return;
		}
		playing = { list, index, state };
		jumps = JUKEBOX_LOOP_JUMPS;
		markReady(state.track);
		paintMini();
		audio.src = state.audio;
		if (autoplay) {
			audio.play().catch(() => paint());
		}
		paint();
		prepareNext();
	};

	audio.addEventListener('ended', () => {
		if (repeatOne || !playing) {
			// a song without a loop starts again
			audio.currentTime = 0;
			jumps = JUKEBOX_LOOP_JUMPS;
			audio.play().catch(() => paint());
			return;
		}
		const list = lists[playing.list];
		playAt(playing.list, (playing.index + 1) % list.length, true);
	});

	const toggleFavorite = async track => {
		const on = !track.favorite;
		try {
			await jukeboxFavorite(id, track.id, on);
		} catch (error) {
			showFailure(on ? t('Could not add the song to your favorites') : t('Could not take the song out of your favorites'), error.message, () => toggleFavorite(track));
			return;
		}
		track.favorite = on;
		[...rows()].forEach(r => {
			if (lists[r.dataset.list][Number(r.dataset.index)]?.id === track.id) {
				jukeboxPaintHeart(r.querySelector('.jukebox-fav'), on);
			}
		});
		if (playing?.state.track.id === track.id) {
			playing.state.track.favorite = on;
			jukeboxPaintHeart(heart, on);
		}
	};

	const show = (state, autoplay) => {
		if (state.status === 'ready') {
			showOnly(mini);
			takeLists(state);
			open.querySelector('[data-jukebox-open-label]').textContent = t('Soundtrack');
			const index = Math.max(0, lists.songs.findIndex(track => track.id === state.track.id));
			playing = { list: 'songs', index, state };
			jumps = JUKEBOX_LOOP_JUMPS;
			paintMini();
			audio.src = state.audio;
			if (autoplay) {
				audio.play().catch(() => paint());
			}
			paint();
			prepareNext();
			watchMore(state);
			return;
		}
		const text = panel.querySelector('[data-jukebox-none-text]');
		const help = panel.querySelector('[data-jukebox-none-help]');
		// the biggest files of the game: they tell which package the jukebox does not read yet
		const files = (state.unread || []).map(u => u.ext + ' · ' + formatSize(u.size) + (u.note ? ' · ' + u.note : '')).join('; ');
		if (state.status === 'none' && files) {
			help.textContent = t('Its music is packed in a way the jukebox cannot read yet. Nothing is wrong with the game.') + ' ' + t('Biggest files of the game: %v', files);
		}
		if (state.status === 'off') {
			text.textContent = t('The jukebox is not available');
			help.textContent = t('It needs vgmstream-cli next to SLMW, and prod.keys, to read the music of the games.');
		} else if (state.status === 'error') {
			text.textContent = t('The music of this game could not be read');
			help.textContent = state.error || '';
		}
		showOnly(none);
	};

	// while the server looks at more of the game, the lists grow: asked again every few seconds,
	// the song playing stays as it is
	const moreHint = panel.querySelector('[data-jukebox-more]');
	let moreTimer = 0;
	const watchMore = state => {
		clearTimeout(moreTimer);
		moreHint.hidden = !state.more;
		if (!state.more) {
			return;
		}
		moreTimer = setTimeout(async () => {
			let next;
			try {
				next = await jukeboxState(id, -1, false);
			} catch {
				watchMore(state);
				return;
			}
			if (playing && next.songs) {
				const playingId = playing.state.track.id;
				takeLists(next);
				const index = lists[playing.list].findIndex(track => track.id === playingId);
				if (index >= 0) {
					playing.index = index;
				}
				const list = lists[playing.list];
				which.textContent = repeatOne ? t('Track %v of %v · loops this one', playing.index + 1, list.length) : t('Track %v of %v · plays them in order', playing.index + 1, list.length);
				paint();
			}
			watchMore(next);
		}, 5000);
	};

	const load = async autoplay => {
		if (busy) {
			return;
		}
		busy = true;
		try {
			showOnly(working);
			const state = await jukeboxWait(id, -1, () => false);
			loaded = true;
			show(state, autoplay);
		} catch (error) {
			showFailure(t('Could not prepare the music'), error.message);
			panel.hidden = true;
			open.setAttribute('aria-expanded', 'false');
		} finally {
			busy = false;
		}
	};

	open.addEventListener('click', () => {
		if (panel.hidden) {
			panel.hidden = false;
			open.setAttribute('aria-expanded', 'true');
			if (!loaded) {
				load(true);
			} else if (playing) {
				audio.play().catch(() => paint());
			}
			return;
		}
		if (playing && audio.paused) {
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
	repeat.addEventListener('click', () => {
		repeatOne = !repeatOne;
		repeat.classList.toggle('is-on', repeatOne);
		repeat.setAttribute('aria-pressed', String(repeatOne));
		if (playing) {
			paintMini();
		}
	});
	heart.addEventListener('click', () => {
		if (playing) {
			toggleFavorite(lists[playing.list][playing.index] || playing.state.track);
		}
	});
	soundsButton.addEventListener('click', () => {
		soundList.hidden = !soundList.hidden;
		soundsButton.setAttribute('aria-expanded', String(!soundList.hidden));
		soundsButton.textContent = soundList.hidden ? t('Show %v short sounds', lists.sounds.length) : t('Hide the short sounds');
	});
	bar.addEventListener('click', event => jukeboxSeek(bar, audio, trackOf(), event));
}

function initJukeboxPage() {
	const page = document.querySelector('[data-jukebox]');
	if (!page) {
		return;
	}
	const readJSON = name => {
		try {
			return JSON.parse(document.getElementById(name)?.textContent || '[]') || [];
		} catch (e) {
			return [];
		}
	};
	const games = readJSON('jukeboxGames');
	const favorites = readJSON('jukeboxSongs');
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
		window.location.href = page.dataset.back || '/jukebox.html';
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
	const songOf = page.querySelector('[data-jukebox-song-of]');
	const dots = page.querySelector('[data-jukebox-dots]');
	const fill = page.querySelector('[data-jukebox-fill]');
	const loopBar = page.querySelector('[data-jukebox-loopbar]');
	const timeNow = page.querySelector('[data-jukebox-time]');
	const timeAll = page.querySelector('[data-jukebox-duration]');
	const playButton = page.querySelector('[data-jukebox-play]');
	const playIcon = page.querySelector('[data-jukebox-play-icon]');
	const shuffleButton = page.querySelector('[data-jukebox-shuffle]');
	const heart = page.querySelector('[data-jukebox-heart]');
	const queue = page.querySelector('[data-jukebox-queue]');
	const bar = page.querySelector('[data-jukebox-bar]');
	const viz = page.querySelector('[data-jukebox-viz]');
	const modeGroup = page.querySelector('[data-jukebox-mode]');
	const perGroup = page.querySelector('[data-jukebox-per]');
	const favCount = page.querySelector('[data-jukebox-fav-count]');
	const gameById = new Map(games.map(game => [game.id, game]));

	const states = new Map(); // the state of the main track of each game, with its songs
	let mode = new URLSearchParams(window.location.search).get('songs') === 'fav' && favorites.length ? 'fav' : 'all';
	let per = ['1', '3', '0'].includes(localStorage.getItem(JUKEBOX_PER_KEY)) ? Number(localStorage.getItem(JUKEBOX_PER_KEY)) : 3;
	let shuffle = true;
	let order = []; // indexes of games, or of favorites
	let current = 0; // where in the order
	let song = 0; // the song of the game, in "all"
	let track = null;
	let playingGame = null;
	let jumps = 0;
	let wanted = true; // the user wants it to play
	let ticket = 0; // what is shown; a new one stops what was asked for the one before
	let skipped = 0;
	let preparing = null;

	const items = () => (mode === 'fav' ? favorites : games);
	const shuffled = () => {
		const indexes = items().map((_, i) => i);
		if (shuffle) {
			for (let i = indexes.length - 1; i > 0; i--) {
				const j = Math.floor(Math.random() * (i + 1));
				[indexes[i], indexes[j]] = [indexes[j], indexes[i]];
			}
		}
		return indexes;
	};
	const at = k => items()[order[((k % order.length) + order.length) % order.length]];
	// the game at a place of the order, in either mode
	const gameAt = k => (mode === 'fav' ? gameById.get(at(k)?.game) : at(k));
	// a cover of the app or of the cover server only, never another kind of address
	const coverOf = game => {
		const cover = String(game?.cover || '');
		return /^(\/(?!\/)|https:\/\/)/.test(cover) && !cover.includes('\\') ? cover : '/resources/static/noimage.png';
	};
	// how many songs of a game play before the next game
	const songsOf = state => {
		const all = state?.songs?.length || 0;
		return per > 0 ? Math.min(per, all) : all;
	};

	const paintSelectors = () => {
		modeGroup.querySelectorAll('button').forEach(button => button.setAttribute('aria-pressed', String(button.dataset.value === mode)));
		perGroup.querySelectorAll('button').forEach(button => button.setAttribute('aria-pressed', String(Number(button.dataset.value) === per)));
		perGroup.classList.toggle('is-off', mode === 'fav');
		favCount.textContent = favorites.filter(f => !f.off).length;
	};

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
	jukeboxLoop(audio, () => track, () => {
		if (jumps > 0) {
			jumps--;
			return true;
		}
		return false;
	}, paint);

	const paintSong = state => {
		const count = mode === 'fav' ? 0 : songsOf(state);
		dots.replaceChildren();
		songOf.textContent = count > 1 ? ' · ' + t('song %v of %v', song + 1, count) : '';
		if (count > 1) {
			for (let i = 0; i < count; i++) {
				const dot = document.createElement('i');
				dot.classList.toggle('is-on', i === song);
				dots.append(dot);
			}
		}
	};

	const renderQueue = () => {
		queue.replaceChildren();
		const count = Math.min(10, order.length - 1);
		for (let k = 1; k <= count; k++) {
			const game = gameAt(current + k);
			if (!game) {
				continue;
			}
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
			const label = mode === 'fav' ? at(current + k).name + ' · ' + game.name : game.name;
			item.title = label;
			item.setAttribute('aria-label', label);
			const image = document.createElement('img');
			image.alt = '';
			image.loading = 'lazy';
			image.src = coverOf(game);
			item.append(image);
			item.addEventListener('click', () => go(k));
			queue.append(item);
		}
	};

	// prepare makes the server get the music of the next games ready while this one plays
	const prepare = () => {
		const mine = ticket;
		for (let k = 1; k < Math.min(order.length, 6); k++) {
			const game = gameAt(current + k);
			if (!game) {
				continue;
			}
			const trackId = mode === 'fav' ? at(current + k).track : -1;
			const state = states.get(game.id);
			if (mode === 'all' && state && state.status !== 'working' && state.status !== 'idle') {
				continue;
			}
			const key = game.id + '/' + trackId;
			if (mode === 'fav' && states.get(key)) {
				continue;
			}
			if (preparing === key) {
				return;
			}
			preparing = key;
			jukeboxWait(game.id, trackId, () => mine !== ticket, s => {
				if (trackId < 0) {
					states.set(game.id, s);
				}
			}).then(s => {
				if (s) {
					states.set(trackId < 0 ? game.id : key, s);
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

	const show = async (k, s, animate) => {
		current = k;
		song = s;
		const mine = ++ticket;
		preparing = null;
		const game = gameAt(k);
		const sameGame = playingGame === game;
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
			cover.classList.remove('is-swap');
			renderQueue();
			paint();
		};
		if (animate && !sameGame && !jukeboxReducedMotion()) {
			cover.classList.add('is-swap');
			setTimeout(() => {
				if (mine === ticket) {
					apply();
				}
			}, 320);
		} else {
			apply();
		}
		playingGame = game;
		let state;
		try {
			if (mode === 'fav') {
				state = await jukeboxWait(game.id, at(k).track, () => mine !== ticket);
			} else {
				state = await jukeboxWait(game.id, -1, () => mine !== ticket, x => states.set(game.id, x));
				if (state) {
					states.set(game.id, state);
				}
				const wantedSong = state?.songs?.[song];
				if (state?.status === 'ready' && song > 0 && wantedSong && wantedSong.id !== state.track.id) {
					state = await jukeboxWait(game.id, wantedSong.id, () => mine !== ticket);
				}
			}
		} catch (error) {
			state = { status: 'error', error: error.message };
		}
		if (!state || mine !== ticket) {
			return;
		}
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
					show(current + 1, 0, true);
				}
			}, 1200);
			return;
		}
		skipped = 0;
		track = state.track;
		jumps = JUKEBOX_LOOP_JUMPS;
		trackName.textContent = track.name;
		loopChip.hidden = !track.loop;
		jukeboxPaintHeart(heart, !!track.favorite);
		paintSong(mode === 'fav' ? null : states.get(game.id));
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
		// the next song of this game first, then the next games
		const next = mode === 'all' ? states.get(game.id)?.songs?.[song + 1] : null;
		if (next && song + 1 < songsOf(states.get(game.id)) && !next.ready) {
			jukeboxState(game.id, next.id, true).catch(() => {});
		}
		prepare();
	};

	// next and previous go song by song: past the songs of a game, to the next game
	const next = () => {
		skipped = 0;
		const state = mode === 'all' ? states.get(gameAt(current)?.id) : null;
		if (state && song + 1 < songsOf(state)) {
			show(current, song + 1, true);
		} else {
			show(current + 1, 0, true);
		}
	};
	const previous = () => {
		skipped = 0;
		if (mode === 'all' && song > 0) {
			show(current, song - 1, true);
		} else {
			show(current - 1, 0, true);
		}
	};
	const go = k => {
		skipped = 0;
		show(current + k, 0, true);
	};
	const restart = () => {
		order = shuffled();
		current = 0;
		playingGame = null;
		paintSelectors();
		show(0, 0, true);
	};

	audio.addEventListener('ended', () => {
		skipped = 0;
		next();
	});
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
	page.querySelector('[data-jukebox-next]').addEventListener('click', next);
	page.querySelector('[data-jukebox-prev]').addEventListener('click', previous);
	shuffleButton.addEventListener('click', () => {
		shuffle = !shuffle;
		shuffleButton.classList.toggle('is-on', shuffle);
		shuffleButton.setAttribute('aria-pressed', String(shuffle));
		// what is playing stays; the others follow it in the new order
		const playingIndex = order[((current % order.length) + order.length) % order.length];
		order = shuffled();
		order.splice(order.indexOf(playingIndex), 1);
		order.unshift(playingIndex);
		current = 0;
		renderQueue();
		prepare();
		toast(shuffle ? t('Shuffle on') : t('In the order of the list'));
	});
	const toggleHeart = async () => {
		const game = gameAt(current);
		if (!track || !game) {
			return;
		}
		const on = !track.favorite;
		try {
			await jukeboxFavorite(game.id, track.id, on);
			track.favorite = on;
			jukeboxPaintHeart(heart, on);
			// the list stays as it is while it plays: a song no longer liked is only marked
			const found = favorites.find(f => f.game === game.id && f.track === track.id);
			if (found) {
				found.off = !on;
			} else if (on) {
				favorites.push({ game: game.id, track: track.id, name: track.name });
			}
			paintSelectors();
			toast(on ? t('Added to your favorite songs') : t('Removed from your favorite songs'));
		} catch (error) {
			toast(error.message);
		}
	};
	heart.addEventListener('click', toggleHeart);
	modeGroup.addEventListener('click', event => {
		const button = event.target.closest('button');
		if (!button || button.dataset.value === mode) {
			return;
		}
		if (button.dataset.value === 'fav' && !favorites.some(f => !f.off)) {
			toast(t('You have no favorite songs among these games yet'));
			return;
		}
		mode = button.dataset.value;
		// the songs no longer liked leave the list when it is made again
		for (let i = favorites.length - 1; i >= 0; i--) {
			if (favorites[i].off) {
				favorites.splice(i, 1);
			}
		}
		restart();
	});
	perGroup.addEventListener('click', event => {
		const button = event.target.closest('button');
		if (!button || mode === 'fav') {
			return;
		}
		per = Number(button.dataset.value);
		localStorage.setItem(JUKEBOX_PER_KEY, String(per));
		paintSelectors();
		if (track) {
			const state = states.get(gameAt(current)?.id);
			if (song >= songsOf(state)) {
				song = Math.max(0, songsOf(state) - 1);
			}
			paintSong(state);
		}
	});
	bar.addEventListener('click', event => jukeboxSeek(bar, audio, track, event));
	document.addEventListener('keydown', event => {
		if (event.altKey || event.ctrlKey || event.metaKey || event.target.closest?.('input, textarea, select')) {
			return;
		}
		if (event.key === 'Escape') {
			exit();
		} else if (event.key === ' ' && !event.target.closest?.('button, a')) {
			event.preventDefault();
			playButton.click();
		} else if (event.key === 'ArrowRight') {
			next();
		} else if (event.key === 'ArrowLeft') {
			previous();
		} else if (event.key === 'f' || event.key === 'F') {
			toggleHeart();
		}
	});

	paintSelectors();
	order = shuffled();
	show(0, 0, false);
	playButton.focus();
}

// The page of the jukebox: "What the Library shows" opens it with the filters the Library had
// last, which the Library keeps here.
function initJukeboxStart() {
	if (document.body.dataset.page === 'index') {
		const query = new URLSearchParams(window.location.search);
		query.delete('page');
		query.delete('per_page');
		[...query.keys()].forEach(key => {
			if (!query.get(key)) {
				query.delete(key);
			}
		});
		localStorage.setItem(JUKEBOX_LIBRARY_KEY, query.toString());
	}
	const library = document.querySelector('[data-jukebox-library]');
	const saved = localStorage.getItem(JUKEBOX_LIBRARY_KEY);
	if (library && saved) {
		library.href = '/jukebox.html?' + saved;
	}
}

// The games without music, on the page of the jukebox: the card opens their list, grouped by cause
// or by game; the games not looked at yet can be looked at, one after another, and the page comes
// back with what was found.
function initJukeboxNoMusic() {
	const section = document.querySelector('[data-jukebox-nomusic]');
	const open = document.querySelector('[data-jukebox-nomusic-open]');
	if (!section || !open) {
		return;
	}
	const KEY = 'slm-jukebox-nomusic';
	const show = on => {
		section.hidden = !on;
		open.setAttribute('aria-expanded', String(on));
		sessionStorage.setItem(KEY, on ? '1' : '');
	};
	open.addEventListener('click', () => {
		show(section.hidden);
		if (!section.hidden) {
			section.scrollIntoView({ block: 'nearest', behavior: matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth' });
		}
	});
	const by = section.querySelector('[data-jukebox-nomusic-by]');
	if (by) {
		by.addEventListener('click', event => {
			const button = event.target.closest('button[data-value]');
			if (!button) {
				return;
			}
			by.querySelectorAll('button').forEach(b => b.setAttribute('aria-pressed', String(b === button)));
			section.querySelectorAll('[data-jukebox-nomusic-list]').forEach(list => {
				list.hidden = list.dataset.jukeboxNomusicList !== button.dataset.value;
			});
		});
	}
	const look = section.querySelector('[data-jukebox-look]');
	const text = look && look.querySelector('[data-jukebox-look-text]');
	const spin = look && look.querySelector('[data-jukebox-look-spin]');
	const start = look && look.querySelector('[data-jukebox-look-start]');
	const watch = async () => {
		for (;;) {
			let state;
			try {
				const response = await fetch('/api/jukebox-look', { headers: { Accept: 'application/json' } });
				state = await response.json();
			} catch {
				return;
			}
			if (!state.running) {
				sessionStorage.setItem(KEY, '1');
				window.location.reload();
				return;
			}
			text.textContent = t('Looking at %v of %v games…', state.done.toLocaleString(document.documentElement.lang || undefined), state.total.toLocaleString(document.documentElement.lang || undefined));
			await new Promise(resolve => setTimeout(resolve, 3000));
		}
	};
	if (start) {
		start.addEventListener('click', async () => {
			start.hidden = true;
			spin.hidden = false;
			try {
				const response = await fetch('/api/jukebox-look', { method: 'POST', headers: { Accept: 'application/json' } });
				const state = await response.json();
				if (!state.running) {
					window.location.reload();
					return;
				}
			} catch {
				start.hidden = false;
				spin.hidden = true;
				return;
			}
			watch();
		});
	}
	if (look && look.dataset.running === 'true') {
		watch();
	}
	show(sessionStorage.getItem(KEY) === '1');
}

function initJukebox() {
	initJukeboxTitle();
	initJukeboxPage();
	initJukeboxStart();
	initJukeboxNoMusic();
}
