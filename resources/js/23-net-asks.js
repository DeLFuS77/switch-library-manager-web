// A game asked for from the parental controls of NXDock: a notice on top of any page, for the user of the
// console, with Install (it goes to the console, which installs it without asking) and Not now.
// One of the files joined into resources/static/web.js by scripts/build-js.mjs, in the order of their names.

const NET_ASKS_POLL_MS = 12000;
// more than these wait below, so the page is not all notices
const NET_ASKS_SHOWN = 3;

function initNetAsks() {
	const main = document.querySelector('#main > .container-xxl');
	if (!main) {
		return;
	}
	const area = document.createElement('div');
	const more = document.createElement('div');
	more.className = 'small text-body-secondary mt-1';
	more.hidden = true;
	area.setAttribute('role', 'status');
	area.setAttribute('aria-live', 'polite');
	area.appendChild(more);
	main.prepend(area);
	const shown = new Map(); // console and title ID -> its notice
	let timer = 0;
	let stopped = false;

	const notice = (ask, key) => {
		const box = document.createElement('div');
		box.className = 'net-pair net-ask mt-2';

		if (ask.cover) {
			const cover = document.createElement('img');
			cover.className = 'net-ask-cover';
			cover.src = ask.cover;
			cover.alt = '';
			box.appendChild(cover);
		} else {
			const icon = document.createElement('span');
			icon.className = 'bi bi-controller flex-shrink-0';
			icon.setAttribute('aria-hidden', 'true');
			box.appendChild(icon);
		}

		const text = document.createElement('div');
		text.className = 'net-pair-text';
		const title = document.createElement('div');
		title.className = 'small text-body-secondary';
		title.textContent = t('A game was asked for') + ' · ' + ask.console;
		const name = document.createElement('strong');
		name.textContent = ask.game;
		text.append(title, name);
		box.appendChild(text);

		const decline = document.createElement('button');
		decline.type = 'button';
		decline.className = 'btn btn-sm btn-outline-secondary';
		decline.textContent = t('Not now');
		const accept = document.createElement('button');
		accept.type = 'button';
		accept.className = 'btn btn-sm net-pair-accept';
		accept.textContent = t('Install');
		const buttons = document.createElement('div');
		buttons.className = 'net-ask-buttons d-flex gap-3';
		buttons.append(decline, accept);
		box.appendChild(buttons);

		const decide = action => {
			decline.disabled = accept.disabled = true;
			setButtonBusy(action === 'accept' ? accept : decline, true);
			const again = () => {
				setButtonBusy(accept, false);
				setButtonBusy(decline, false);
				decline.disabled = accept.disabled = false;
			};
			apiFetch('/api/install/asks/' + encodeURIComponent(ask.keyId) + '/' + encodeURIComponent(ask.titleId), { method: 'POST', body: new URLSearchParams({ action }) })
				.then(response => readJSON(response).then(json => ({ response, json })))
				.then(({ response, json }) => {
					if (!response.ok) {
						const error = json.globalError || {};
						showFailure(error.strongMessage || t('Could not answer'), error.message || response.statusText);
						if (response.status !== 410) {
							again();
							return;
						}
					} else if (action === 'accept') {
						showToast('alert-success', 'bi-check-circle-fill', '', t('%v goes to %v.', ask.game, ask.console));
					}
					box.remove();
					shown.delete(key);
					clearTimeout(timer);
					poll();
				})
				.catch(() => {
					again();
					showFailure(t('Could not answer'), t('Could not reach the server.'), () => decide(action));
				});
		};
		decline.addEventListener('click', () => decide('decline'));
		accept.addEventListener('click', () => decide('accept'));
		return box;
	};

	const poll = () => {
		timer = 0;
		if (stopped || document.hidden) {
			return;
		}
		fetch('/api/install/asks', { headers: { Accept: 'application/json' } })
			.then(response => {
				if (!response.ok) {
					// signed out, or a page that is not of the app: stop asking
					stopped = response.status === 401 || response.status === 403 || response.status === 404;
					return null;
				}
				return response.json();
			})
			.then(list => {
				if (!Array.isArray(list)) {
					return;
				}
				const first = list.slice(0, NET_ASKS_SHOWN);
				const waiting = new Set(first.map(ask => ask.keyId + ask.titleId));
				// answered in another tab
				shown.forEach((box, key) => {
					if (!waiting.has(key)) {
						box.remove();
						shown.delete(key);
					}
				});
				first.forEach(ask => {
					const key = ask.keyId + ask.titleId;
					if (!shown.has(key)) {
						const box = notice(ask, key);
						shown.set(key, box);
						more.before(box);
					}
				});
				const rest = list.length - first.length;
				more.hidden = rest <= 0;
				more.textContent = rest === 1 ? t('1 more waiting') : t('%v more waiting', rest);
			})
			.catch(() => {})
			.finally(() => {
				if (!stopped && !timer) {
					timer = setTimeout(poll, NET_ASKS_POLL_MS);
				}
			});
	};

	document.addEventListener('visibilitychange', () => {
		if (!document.hidden && !timer && !stopped) {
			poll();
		}
	});
	poll();
}

document.addEventListener('DOMContentLoaded', initNetAsks);
