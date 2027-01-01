// Several games of the Library sent to a console at once: with games selected, Send to console
// opens a window with what the console lacks of each (the game, its newest update, its DLC), the
// size of it all and the room left on its SD card, and sends what stays ticked.
// One of the files joined into resources/static/web.js by scripts/build-js.mjs, in the order of their names.

function initNetBatch() {
	const button = document.querySelector('[data-net-batch-open]');
	const form = document.querySelector('[data-net-batch]');
	const modalElement = document.getElementById('netBatch');
	if (!button || !form || !modalElement) {
		return;
	}
	const part = name => form.querySelector('[data-net-batch-' + name + ']');
	const select = part('console'), withDlc = part('dlc'), send = part('send');
	const chosen = () => [...document.querySelectorAll('[data-library-item]:checked')].map(item => item.value);
	// the title IDs asked about, what the console lacks of them, and the games unticked by hand
	let ids = [], batch = null, asked = 0;
	const left = new Set();

	// the button shows for a user with a console, asked the first time something is selected
	let looked = false;
	const look = () => {
		if (looked || !chosen().length) {
			return;
		}
		looked = true;
		fetch('/api/install/consoles', { headers: { Accept: 'application/json' } })
			.then(response => (response.ok ? response.json() : {}))
			.then(answer => {
				const consoles = answer.enabled ? answer.consoles || [] : [];
				select.replaceChildren(...consoles.map(console => new Option(console.name, console.id)));
				button.hidden = !consoles.length;
			})
			.catch(() => {
				looked = false;
			});
	};
	document.addEventListener('change', e => {
		if (e.target.matches('[data-library-item]')) {
			look();
		}
	});
	document.querySelector('[data-library-all]')?.addEventListener('click', () => setTimeout(look));

	const showError = message => {
		part('error').textContent = message;
		part('error').hidden = !message;
	};
	// the files that go of a game, with or without its DLC
	const filesOf = game => game.files.filter(file => withDlc.checked || file.kind !== 'dlc');
	const sizeOf = files => files.reduce((size, file) => size + file.size, 0);
	const span = (className, text) => {
		const element = document.createElement('span');
		element.className = className;
		element.textContent = text;
		return element;
	};
	const dlcCount = (count, missing) => {
		if (missing) {
			return count === 1 ? t('1 DLC missing') : t('%v DLC missing', count);
		}
		return count === 1 ? '1 DLC' : t('%v DLC', count);
	};
	const whatGoes = (game, files) => {
		if (!files.length) {
			return game.waiting ? t('Waiting for the console already') : game.files.length ? dlcCount(game.files.length, true) : t('Nothing missing');
		}
		const parts = [];
		files.filter(file => file.kind !== 'dlc').forEach(file => parts.push(file.kind === 'game' ? t('Game') : t('Update') + ' v' + file.version));
		const dlc = files.filter(file => file.kind === 'dlc').length;
		if (dlc) {
			parts.push(dlcCount(dlc, false));
		}
		return parts.join(' · ');
	};

	// the total, the room on the SD card before and after, and what to know before sending
	const showTotal = () => {
		const going = batch.games.map(game => ({ game, files: filesOf(game) })).filter(each => each.files.length && !left.has(each.game.titleId));
		const files = going.flatMap(each => each.files);
		const size = sizeOf(files);
		const system = batch.system;
		part('total').textContent = !files.length ? t('Nothing to send') : files.length === 1 ? t('1 file, %v', formatSize(size)) : t('%v files, %v', files.length, formatSize(size));
		const room = system && system.sdTotal > 0;
		const over = room && size > system.sdFree;
		part('free').textContent = room ? t('SD card: %v free, %v after this', formatSize(system.sdFree), formatSize(Math.max(0, system.sdFree - size))) : '';
		const bar = part('bar');
		bar.hidden = !room;
		if (room) {
			const used = (system.sdTotal - system.sdFree) / system.sdTotal * 100;
			bar.classList.toggle('is-over', over);
			bar.querySelector('.is-used').style.width = used.toFixed(2) + '%';
			bar.querySelector('.is-new').style.width = Math.min(100 - used, size / system.sdTotal * 100).toFixed(2) + '%';
		}
		part('note').textContent = [batch.compressed && files.length ? t('NSZ and XCZ take more room once installed.') : '', t('The console asks before installing: open NXDock on it.')].filter(Boolean).join(' ');
		const warnings = [];
		if (!batch.known) {
			warnings.push(t('This console has not told what is installed on it: everything chosen goes.'));
		}
		if (over) {
			warnings.push(t('Not enough room on the SD card: %v to install, %v free.', formatSize(size), formatSize(system.sdFree)));
		}
		if (system && (!system.sigpatches || system.sigpatches.toLowerCase() === 'none')) {
			warnings.push(t('This console has no sigpatches: the game installs, but without them it does not start.'));
		}
		if (files.length > batch.room) {
			warnings.push(t('At most 50 files wait for a console at once: %v are left to send later.', files.length - batch.room));
		}
		part('warnings').replaceChildren(...warnings.map(text => {
			const item = document.createElement('li');
			const icon = span('bi bi-exclamation-triangle me-2', '');
			icon.setAttribute('aria-hidden', 'true');
			item.append(icon, document.createTextNode(text));
			return item;
		}));
		part('warnings').hidden = !warnings.length;
		send.disabled = !files.length || !batch.room;
	};

	const showGames = () => {
		part('games').replaceChildren(...batch.games.map((game, i) => {
			const files = filesOf(game);
			const item = document.createElement('li');
			const row = document.createElement('label');
			row.className = 'net-batch-game' + (files.length ? '' : ' is-whole');
			row.htmlFor = 'net-batch-' + i;
			const box = document.createElement('input');
			box.type = 'checkbox';
			box.className = 'form-check-input';
			box.id = 'net-batch-' + i;
			box.checked = files.length > 0 && !left.has(game.titleId);
			box.disabled = !files.length;
			box.addEventListener('change', () => {
				if (box.checked) {
					left.delete(game.titleId);
				} else {
					left.add(game.titleId);
				}
				showTotal();
			});
			const text = document.createElement('span');
			text.className = 'd-grid';
			const what = span('net-batch-what', whatGoes(game, files));
			if (game.needsFirmware && files.length) {
				what.append(' · ', span('is-warning', t('Needs firmware %v', game.needsFirmware)));
			}
			text.append(span('text-break', game.name || game.titleId), what);
			row.append(box, text, span('net-batch-size small', files.length ? formatSize(sizeOf(files)) : ''));
			item.append(row);
			return item;
		}));
		showTotal();
	};

	// what the console chosen lacks; an answer that comes after another console was chosen is left
	const ask = () => {
		const turn = ++asked;
		batch = null;
		showError('');
		send.disabled = true;
		part('total').textContent = t('Looking at the files…');
		apiFetch('/api/install/consoles/' + encodeURIComponent(select.value) + '/games?dlc=true&ids=' + ids.join(','), { headers: { Accept: 'application/json' } })
			.then(response => readJSON(response).then(json => {
				if (!response.ok) {
					throw new Error(netErrorMessage(response, json));
				}
				if (turn === asked) {
					batch = json;
					showGames();
				}
			}))
			.catch(e => {
				if (turn === asked) {
					part('total').textContent = '';
					showError(e.message || t('Could not reach the server.'));
				}
			});
	};
	select.addEventListener('change', ask);
	withDlc.addEventListener('change', () => batch && showGames());
	button.addEventListener('click', () => {
		ids = chosen();
		left.clear();
		part('games').replaceChildren();
		part('warnings').hidden = true;
		part('bar').hidden = true;
		part('free').textContent = part('note').textContent = '';
		Modal.getOrCreateInstance(modalElement).show();
		ask();
	});
	form.addEventListener('submit', e => {
		e.preventDefault();
		if (!batch) {
			return;
		}
		const titleIds = batch.games.filter(game => filesOf(game).length && !left.has(game.titleId)).map(game => game.titleId);
		showError('');
		setButtonBusy(send, true);
		apiFetch('/api/install/consoles/' + encodeURIComponent(select.value) + '/games', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ titleIds, dlc: withDlc.checked }) })
			.then(response => readJSON(response).then(json => {
				if (!response.ok) {
					throw new Error(netErrorMessage(response, json));
				}
				Modal.getOrCreateInstance(modalElement).hide();
				document.querySelector('[data-library-none]')?.click();
				showToast('alert-success', 'bi-check-circle-fill', '', json.left
					? t('Sent: the console asks before installing. %v files are left: send them once it has installed these.', json.left)
					: t('Sent: the console asks before installing.'));
			}))
			.catch(error => showError(error.message || t('Could not reach the server.')))
			.finally(() => setButtonBusy(send, false));
	});
}

document.addEventListener('DOMContentLoaded', initNetBatch);
