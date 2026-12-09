// Small behaviors of some pages: long texts, what is new, cover transitions, settings sections.
// One of the files joined into resources/static/web.js by scripts/build-js.mjs, in the order of their names.

// a long text shows its start, with a button for the rest
function initCollapsibleText() {
	document.querySelectorAll('[data-collapsible]').forEach(wrap => {
		const button = wrap.parentElement.querySelector('[data-collapsible-toggle]');
		if (!button) {
			return;
		}
		wrap.classList.add('is-collapsed');
		// short enough: shown whole, without a button
		if (wrap.scrollHeight <= wrap.clientHeight + 24) {
			wrap.classList.remove('is-collapsed');
			return;
		}
		button.hidden = false;
		button.addEventListener('click', () => {
			const collapsed = wrap.classList.contains('is-collapsed');
			if (collapsed) {
				wrap.style.maxHeight = wrap.scrollHeight + 'px';
				wrap.classList.remove('is-collapsed');
			} else {
				wrap.style.maxHeight = '';
				wrap.classList.add('is-collapsed');
			}
			button.textContent = collapsed ? button.dataset.less : button.dataset.more;
		});
	});
}

// Update now and Go back: the app puts the other version in place and starts it (see
// selfupdate.go), once no work goes on (see updatewait.go); the page tells what it waits for,
// shows the download, waits for the server to answer again and opens the library. Check now asks
// GitHub at once.
function initSelfUpdate() {
	const status = document.querySelector('[data-update-status]');
	const bar = document.querySelector('[data-update-progress]');
	const cancel = document.querySelector('[data-update-cancel]');
	const firstStatus = status ? status.textContent : '';
	const buttons = () => document.querySelectorAll('[data-update-install], [data-update-rollback], [data-update-check]');
	// without a line of its own (the notice of every page), a toast, once for each text
	let said = '';
	const say = text => {
		if (text === said) {
			return;
		}
		said = text;
		if (status) {
			status.textContent = text;
		} else {
			showToast('alert-info', 'bi-cloud-arrow-down', t('Updating'), text);
		}
	};
	// what the update waits for, with an hourglass; in orange when it is a task paused, which
	// waits for the user
	const sayWaiting = (text, paused) => {
		if (!status) {
			say(text);
			return;
		}
		if (cancel) {
			cancel.hidden = false;
		}
		status.classList.toggle('text-warning-emphasis', !!paused);
		if (text === said) {
			return;
		}
		said = text;
		const icon = document.createElement('span');
		icon.className = 'bi ' + (paused ? 'bi-pause-circle' : 'bi-hourglass-split text-work') + ' me-1';
		icon.setAttribute('aria-hidden', 'true');
		status.replaceChildren(icon, document.createTextNode(text));
	};
	const fail = error => {
		buttons().forEach(button => setButtonBusy(button, false));
		const message = error.message || t('Could not reach the server.');
		said = '';
		if (status) {
			status.classList.remove('text-warning-emphasis');
			status.textContent = message;
		}
		showFailure(t('The update could not go on'), message);
	};
	const post = url =>
		apiFetch(url, { method: 'POST' })
			.then(response => readJSON(response).then(json => ({ response, json })))
			.then(({ response, json }) => {
				if (!response.ok) {
					const error = json.globalError || {};
					throw new Error(error.message || t('Unexpected server response (%v).', response.status));
				}
				return json;
			});
	// the version that runs, or '' when it does not say
	const runningVersion = () => fetch('/update/version', { cache: 'no-store', headers: { Accept: 'application/json' } })
		.then(response => (response.ok ? response.json() : {}))
		.then(json => json.version || '')
		.catch(() => '');
	// what the update does, asked again once answered, so an answer that comes late cannot move
	// the bar back
	let following = null;
	const stopFollowing = () => {
		if (following) {
			clearTimeout(following.timer);
		}
		following = null;
		if (cancel) {
			cancel.hidden = true;
		}
	};
	// the app is back when it answers its health check (a 503 while it starts and a 502 of a
	// proxy are not an answer) and, when it says its version, it is not the one of before,
	// which answers until it stops
	const restart = before => {
		stopFollowing();
		if (bar) {
			bar.hidden = false;
			bar.firstElementChild.style.width = '100%';
		}
		say(t('Installed: the app starts again...'));
		const started = Date.now();
		let answered = false;
		const wait = () => {
			fetch('/healthz', { cache: 'no-store' })
				.then(response => (response.ok ? runningVersion() : Promise.reject(response)))
				.then(version => {
					answered = true;
					if (before && version === before) {
						return Promise.reject(version);
					}
					window.location.assign('/');
				})
				.catch(() => {
					if (Date.now() - started < 120000) {
						setTimeout(wait, 1500);
					} else if (answered) {
						// it answers, still as the version of before: the page says which one runs
						window.location.assign('/');
					} else {
						say(t('The app does not answer: start it again by hand.'));
					}
				});
		};
		setTimeout(wait, 2500);
	};
	// follows the update asked: while it waits for the work, what for (and Cancel); then the
	// download, the check and the start of the new version; or why it did not happen
	const follow = (before, text) => {
		const token = {};
		following = token;
		let began = false;
		const ask = () => fetch('/update/progress', { cache: 'no-store' })
			.then(response => (response.ok ? response.json() : Promise.reject(response)))
			.then(progress => {
				if (following !== token) {
					return;
				}
				if (progress.step === 'restart') {
					restart(before);
					return;
				}
				if (progress.error) {
					stopFollowing();
					if (bar) {
						bar.hidden = true;
					}
					fail(new Error(progress.error));
					return;
				}
				// cancelled from another page, or by the app: nothing more to follow
				if (!progress.asked && !progress.step) {
					stopFollowing();
					buttons().forEach(button => setButtonBusy(button, false));
					said = '';
					if (status) {
						status.classList.remove('text-warning-emphasis');
						status.textContent = firstStatus;
					}
					return;
				}
				if (progress.step === 'wait' && progress.message) {
					sayWaiting(progress.message, progress.paused);
				} else if (progress.step === 'download' || progress.step === 'check') {
					began = true;
					if (cancel) {
						cancel.hidden = true;
					}
					if (status) {
						status.classList.remove('text-warning-emphasis');
					}
					if (bar) {
						bar.hidden = false;
						const percent = progress.total > 0 ? Math.min(100, Math.round((progress.done * 100) / progress.total)) : 0;
						bar.firstElementChild.style.width = percent + '%';
						bar.setAttribute('aria-valuenow', String(percent));
					}
					say(progress.step === 'check' ? t('Checking the new version...') : text);
				}
				token.timer = setTimeout(ask, 700);
			})
			.catch(() => {
				if (following !== token) {
					return;
				}
				// the app stops once the new version is in place: it starts again
				if (began) {
					restart(before);
					return;
				}
				token.timer = setTimeout(ask, 1500);
			});
		ask();
	};
	const run = (url, text, pressed) => {
		buttons().forEach(button => (button.disabled = true));
		setButtonBusy(pressed, true);
		say(text);
		let before = '';
		runningVersion()
			.then(version => {
				before = version;
				return post(url);
			})
			.then(answer => {
				if (answer.waiting && answer.message) {
					sayWaiting(answer.message, answer.paused);
				}
				follow(before, text);
			})
			.catch(error => {
				stopFollowing();
				if (bar) {
					bar.hidden = true;
				}
				fail(error);
			});
	};
	if (cancel) {
		cancel.addEventListener('click', () => {
			setButtonBusy(cancel, true);
			post('/update/cancel')
				.then(json => {
					if (!json.cancelled) {
						return;
					}
					stopFollowing();
					buttons().forEach(button => setButtonBusy(button, false));
					said = '';
					if (status) {
						status.classList.remove('text-warning-emphasis');
						status.textContent = firstStatus;
					}
					showToast('alert-info', 'bi-x-circle', t('Updating'), t('The update was cancelled.'));
				})
				.catch(fail)
				.then(() => setButtonBusy(cancel, false));
		});
	}
	document.querySelectorAll('[data-update-install]').forEach(button =>
		button.addEventListener('click', () => run('/update/install', t('Downloading the new version...'), button))
	);
	document.querySelectorAll('[data-update-rollback]').forEach(button =>
		button.addEventListener('click', () => run('/update/rollback', t('Going back to the version of before...'), button))
	);
	document.querySelectorAll('[data-update-check]').forEach(button =>
		button.addEventListener('click', () => {
			setButtonBusy(button, true);
			post('/update/check')
				.then(json => {
					if (json.version) {
						window.location.reload();
					} else {
						setButtonBusy(button, false);
						showToast('alert-success', 'bi-check-circle', t('Done!'), t('You have the latest version.'));
					}
				})
				.catch(fail);
		})
	);
}

// the window of what is new after an update: once per version and browser, unless the box to
// stop seeing it was ticked (without storage it shows each time, which is harmless)
function initWhatsNew() {
	const element = document.querySelector('[data-whats-new]');
	if (!element) {
		return;
	}
	const seenKey = 'slm-whats-new';
	const offKey = 'slm-whats-new-off';
	const read = key => {
		try {
			return localStorage.getItem(key) || '';
		} catch (e) {
			return '';
		}
	};
	const write = (key, value) => {
		try {
			localStorage.setItem(key, value);
		} catch (e) {
			// not kept: it shows again next time
		}
	};
	if (read(offKey) === '1' || read(seenKey) === element.dataset.whatsNew) {
		element.remove();
		return;
	}
	element.addEventListener('hidden.bs.modal', () => {
		write(seenKey, element.dataset.whatsNew);
		if (element.querySelector('[data-whats-new-off]').checked) {
			write(offKey, '1');
		}
		element.remove();
	});
	// after the page has appeared, and never over another window (the setup wizard)
	setTimeout(() => {
		if (!wizardLoading && !document.querySelector('.modal.show')) {
			Modal.getOrCreateInstance(element).show();
		}
	}, 700);
}

// the cover of the game that is opened flies to the cover of its page (see the view
// transitions in web.scss); only that cover takes part, so the names never repeat
function initCoverTransition() {
	if (!('startViewTransition' in document) || reducedMotion()) {
		return;
	}
	document.addEventListener('click', e => {
		const link = e.target.closest('a[href^="/title/"]');
		const card = link && link.closest('.game-card');
		if (!card || e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey) {
			return;
		}
		document.querySelectorAll('.is-flying').forEach(image => image.classList.remove('is-flying'));
		const image = card.querySelector('.game-cover img');
		if (image) {
			image.classList.add('is-flying');
		}
	});
	// a transition between pages skipped (another click, the page hidden) is not an error
	const quiet = e => {
		if (e.viewTransition) {
			e.viewTransition.ready.catch(() => {});
			e.viewTransition.finished.catch(() => {});
		}
	};
	window.addEventListener('pageswap', quiet);
	window.addEventListener('pagereveal', quiet);
	// back on the list, the cover that flew is a plain cover again
	window.addEventListener('pageshow', () => {
		setTimeout(() => document.querySelectorAll('.is-flying').forEach(image => image.classList.remove('is-flying')), 600);
	});
}

// Settings: each section of the menu on its own, as a page of its own, instead of one long
// page; the address (#library, #backup...) tells which one, and Save still saves them all
function initSettingsSections() {
	const nav = document.querySelector('.settings-nav');
	const sections = [...document.querySelectorAll('.settings-section')];
	if (nav && sections.length < 2) {
		// a page of its own (Diagnostics): the row of sections shows the active one
		const active = nav.querySelector('.active');
		if (active && nav.scrollWidth > nav.clientWidth) {
			nav.scrollLeft = active.offsetLeft - nav.offsetLeft - 16;
		}
		return;
	}
	if (!nav) {
		return;
	}
	const saveBar = document.querySelector('#settingsForm .save-bar');
	const links = [...nav.querySelectorAll('a[href^="#"]')];
	const show = (id, toTop) => {
		const target = sections.find(section => section.id === id) || sections[0];
		sections.forEach(section => {
			section.hidden = section !== target;
		});
		document.documentElement.setAttribute('data-section', target.id);
		links.forEach(link => {
			const active = link.getAttribute('href') === `#${target.id}`;
			link.classList.toggle('active', active);
			if (active) {
				link.setAttribute('aria-current', 'page');
				// phones: the row of sections scrolls sideways to the active one, the page stays
				if (nav.scrollWidth > nav.clientWidth) {
					const left = link.offsetLeft - nav.offsetLeft;
					if (left < nav.scrollLeft || left + link.offsetWidth > nav.scrollLeft + nav.clientWidth) {
						nav.scrollLeft = left - 16;
					}
				}
			} else {
				link.removeAttribute('aria-current');
			}
		});
		// the backup is not part of the settings form
		if (saveBar) {
			saveBar.hidden = !target.closest('#settingsForm');
		}
		// back to the start of the section only when it is above the window, at once, so the
		// menu does not travel with the page
		const top = target.getBoundingClientRect().top + window.scrollY - 96;
		if (toTop && window.scrollY > top) {
			window.scrollTo({ top: Math.max(0, top), behavior: 'auto' });
		}
	};
	nav.addEventListener('click', e => {
		const link = e.target.closest('a[href^="#"]');
		if (!link) {
			return;
		}
		e.preventDefault();
		history.replaceState(null, '', link.getAttribute('href'));
		show(link.getAttribute('href').slice(1), true);
	});
	window.addEventListener('hashchange', () => show(window.location.hash.slice(1), true));
	// a field the browser or the server finds wrong is shown in its section
	const showField = field => {
		const section = field.closest('.settings-section');
		if (section && section.hidden) {
			show(section.id, false);
		}
		field.scrollIntoView({ block: 'center' });
	};
	document.addEventListener('invalid', e => showField(e.target), true);
	document.addEventListener('slm:show-field', e => showField(e.detail));
	document.documentElement.classList.add('has-settings-sections');
	show(window.location.hash.slice(1), false);
}

// The quick search: Ctrl+K (Cmd+K on a Mac), "/" or the magnifier in the header open it from
// any page. It finds games, series, collections and pages as you type; the arrows choose a
// result and Enter opens it.
const QUICK_SEARCH_DELAY = 120;

