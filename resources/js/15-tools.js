// The tools: packs, measure, Space, Issues, Tune-up and history charts.
// One of the files joined into resources/static/web.js by scripts/build-js.mjs, in the order of their names.

// Space: a copy of a game from another region is deleted, with its updates and DLC, after a
// confirmation; the page shows the library again once it is rescanned.
// The header of the game page clips what goes out of it (its blurred background), so its
// menus (collections, pack) are placed fixed on the screen, over the rest of the page.
function initHeroMenus() {
	document.querySelectorAll('.title-hero [data-bs-toggle="dropdown"]').forEach(toggle => {
		Dropdown.getOrCreateInstance(toggle, { popperConfig: config => ({ ...config, strategy: 'fixed' }) });
	});
}

// Game page > More > Combine the files: the pack is made as a task, followed on the Tasks page;
// its window closes as it starts.
function initPack() {
	document.querySelectorAll('[data-pack]').forEach(form => {
		const submit = form.querySelector('[type="submit"]');
		// keeping or deleting the separate files is always chosen, nothing is chosen first
		form.addEventListener('change', () => {
			submit.disabled = !form.elements.delete_originals.value;
		});
		form.addEventListener('submit', e => {
			e.preventDefault();
			const choice = form.elements.delete_originals.value;
			if (!choice) {
				return;
			}
			setButtonBusy(submit, true);
			const modal = form.closest('.modal');
			if (modal) {
				Modal.getOrCreateInstance(modal).hide();
			}
			runAsTask(() => postForm('/title/pack', { id: form.dataset.pack, delete_originals: choice }))
				.catch(error => {
					setButtonBusy(submit, false);
					showFailure(t('Could not combine the files'), error.message);
				});
		});
	});
}

// Game page > More > Make a NUP for emulators: the game, its newest update and its DLC made one
// NUP (or .nx) as a task, followed on the Tasks page; keeping or deleting the separate files is
// always chosen, and its window closes as it starts.
function initEmuPack() {
	document.querySelectorAll('[data-emupack]').forEach(form => {
		const submit = form.querySelector('[type="submit"]');
		form.addEventListener('change', () => {
			submit.disabled = !form.elements.delete_originals.value;
		});
		form.addEventListener('submit', e => {
			e.preventDefault();
			const choice = form.elements.delete_originals.value;
			if (!choice) {
				return;
			}
			setButtonBusy(submit, true);
			const modal = form.closest('.modal');
			if (modal) {
				Modal.getOrCreateInstance(modal).hide();
			}
			runAsTask(() => postForm('/title/emupack', { id: form.dataset.emupack, format: form.elements.format.value, delete_originals: choice }))
				.then(() => { setButtonBusy(submit, false); })
				.catch(error => {
					setButtonBusy(submit, false);
					showFailure(t('Could not make the NUP'), error.message);
				});
		});
	});
}

// Game page > More > Optimize for install: the game and its update made one NSP that takes the
// least room installed, as a task followed on the Tasks page; its window closes as it starts.
function initOptimize() {
	document.querySelectorAll('[data-optimize]').forEach(form => {
		const submit = form.querySelector('[type="submit"]');
		form.addEventListener('submit', e => {
			e.preventDefault();
			setButtonBusy(submit, true);
			const modal = form.closest('.modal');
			if (modal) {
				Modal.getOrCreateInstance(modal).hide();
			}
			runAsTask(() => postForm('/title/optimize', { id: form.dataset.optimize }))
				.then(() => { setButtonBusy(submit, false); })
				.catch(error => {
					setButtonBusy(submit, false);
					showFailure(t('Could not optimize the game'), error.message);
				});
		});
	});
}

// Game page > Files > a NUP counted from 0 > Fix for emulators: its metadata is written again as a
// task, at once, followed as the others; the page reloads by itself once the library has read the
// NUP again. Put in the queue, it says so, and the button stays off. A NUP without an icon > Set
// the icon: the cover of its game is given to it the same way.
function initNupFix() {
	initNupTask('[data-nup-fix]', 'nupFix', '/title/nup-fix', t('Fixing…'), null, t('Could not fix the NUP'));
	// the icon is the cover shown, cut as chosen in the window of the crop first
	initNupTask('[data-nup-icon]', 'nupIcon', '/title/nup-icon', t('Setting the icon…'), () => {
		const cover = document.querySelector('.title-cover');
		return cropCover(cover ? cover.getAttribute('src') : '', '').then(crop => crop && (crop.fit ? { cropFit: 'true' } : { cropX: crop.x.toFixed(6), cropY: crop.y.toFixed(6), cropSize: crop.size.toFixed(6) }));
	}, t('Could not set the icon'));
}

// before, when given, is asked first: it answers more fields to send, or nothing to stop
function initNupTask(selector, key, address, busy, before, failure) {
	document.querySelectorAll(selector).forEach(button => {
		const label = [...button.childNodes];
		button.addEventListener('click', () => (before ? before() : Promise.resolve({})).then(fields => {
			if (!fields) {
				return;
			}
			button.disabled = true;
			const spinner = document.createElement('span');
			spinner.className = 'spinner-border spinner-border-sm me-1';
			spinner.setAttribute('aria-hidden', 'true');
			button.replaceChildren(spinner, busy);
			runAsTask(() => apiFetch(address, {
				method: 'POST',
				body: new URLSearchParams({ path: button.dataset[key], ...fields }).toString(),
				headers: { 'Content-type': 'application/x-www-form-urlencoded' }
			})).then(response => readJSON(response).then(json => {
				if (!response.ok) {
					throw new Error((json.globalError && json.globalError.message) || t('Unexpected server response (%v).', response.status));
				}
				if (json.queued) {
					insertQueuedNote(mainContainer(), json.queued);
				}
			})).catch(error => {
				button.replaceChildren(...label);
				button.disabled = false;
				showFailure(failure, error.message);
			});
		}));
	});
}

// the measure of the server fills the compression settings with what compresses fastest here;
// on the Settings page, or in the setup wizard with its own box
function initMeasure(box = document.querySelector('[data-measure]')) {
	if (!box) {
		return;
	}
	const button = box.querySelector('[data-measure-start]');
	const result = box.querySelector('[data-measure-result]');
	const bar = box.querySelector('[data-measure-bar]');
	const format = (text, ...args) => args.reduce((value, arg) => value.replace('%v', arg), text);
	const line = (icon, text) => {
		const row = document.createElement('div');
		const glyph = document.createElement('span');
		glyph.className = `bi ${icon} me-1`;
		glyph.setAttribute('aria-hidden', 'true');
		row.append(glyph, text);
		return row;
	};
	button.addEventListener('click', () => {
		setButtonBusy(button, true);
		result.hidden = false;
		if (bar) {
			bar.hidden = false;
		}
		result.classList.remove('text-danger-emphasis');
		result.replaceChildren(line('bi-hourglass-split', result.dataset.textRunning));
		fetch('/settings/measure', { method: 'POST' })
			.then(response => response.json().catch(() => ({})).then(json => {
				if (!response.ok) {
					throw new Error(json.error || (json.globalError && json.globalError.message) || t('Unexpected server response (%v).', response.status));
				}
				return json;
			}))
			.then(measure => {
				const speeds = measure.results
					.map(trial => `${trial.files}×${trial.threads} → ${trial.speed} MB/s`).join(' · ');
				const lines = [
					line('bi-speedometer2', `${result.dataset.textTrials}: ${speeds}`),
					line('bi-check2-circle', format(result.dataset.textChosen, measure.files_at_once, measure.threads))];
				// what each level costs here, to choose one knowing it
				const level = name => (measure.levels || []).find(measured => measured.level === name);
				if (level('balanced') && level('max')) {
					lines.push(line('bi-stopwatch', format(result.dataset.textLevels, level('balanced').minutes_per_10gb, level('max').minutes_per_10gb)));
				}
				result.replaceChildren(...lines);
				// the server saved them: the fields show them, and a form with nothing else changed
				// stays with nothing to save
				const form = box.closest('form');
				const unchanged = form ? form.classList.contains('is-unchanged') : false;
				[['compress_threads', measure.threads], ['compress_files_at_once', measure.files_at_once]].forEach(([name, value]) => {
					const field = form ? form.elements[name] : null;
					if (field && (field.tagName !== 'SELECT' || [...field.options].some(option => option.value === String(value)))) {
						field.value = String(value);
					}
				});
				if (form && unchanged) {
					form.dispatchEvent(new Event('slm:saved'));
				} else if (form) {
					form.dispatchEvent(new Event('slm:recheck'));
				}
			})
			.catch(error => {
				result.classList.add('text-danger-emphasis');
				result.replaceChildren(line('bi-exclamation-triangle', error.message));
			})
			.finally(() => {
				setButtonBusy(button, false);
				if (bar) {
					bar.hidden = true;
				}
			});
	});
}

// while the Space page is prepared on the server, it asks until it is ready and opens again
function initSpacePreparing() {
	if (!document.querySelector('[data-space-preparing]')) {
		return;
	}
	// a server that does not answer is asked less and less often, up to every half a minute
	let errors = 0;
	const again = () => setTimeout(ask, errors ? Math.min(30000, 1500 * 2 ** errors) : 1000);
	const ask = () => apiFetch('/space/ready', { cache: 'no-store', headers: { Accept: 'application/json' } })
		.then(response => (response.ok ? response.json() : Promise.reject(response)))
		.then(state => {
			errors = 0;
			if (state.ready) {
				window.location.reload();
			} else {
				again();
			}
		})
		.catch(() => {
			errors++;
			again();
		});
	setTimeout(ask, 800);
}

// screenshots that cannot be loaded are hidden; when none can, a note says why
function initScreenshots() {
	const strip = document.querySelector('[data-screenshots]');
	if (!strip) {
		return;
	}
	const images = [...strip.querySelectorAll('img')];
	let failed = 0;
	const fail = image => {
		image.closest('a').hidden = true;
		failed++;
		if (failed === images.length) {
			strip.hidden = true;
			document.querySelector('[data-screenshot-note]').hidden = false;
		}
	};
	images.forEach(image => {
		if (image.complete && image.naturalWidth === 0) {
			fail(image);
		} else {
			image.addEventListener('error', () => fail(image), { once: true });
		}
	});
}

// pages of cards tell the server how many cards fit in a row, which rounds the cards per
// page to whole rows; the first time, or when the width changed, the page is drawn again
function initFullRows() {
	const grid = document.querySelector('.game-grid');
	if (!grid) {
		return;
	}
	const columns = () => getComputedStyle(grid).gridTemplateColumns.split(' ').filter(Boolean).length;
	const stored = () => {
		const match = document.cookie.match(/(?:^|;\s*)slm-columns=(\d+)/);
		return match ? Number(match[1]) : 0;
	};
	const remember = count => {
		document.cookie = `slm-columns=${count}; path=/; max-age=31536000; SameSite=Lax`;
	};
	const count = columns();
	if (count < 2 || count === stored()) {
		return;
	}
	remember(count);
	// once per width, so a page that cannot fill its rows is never drawn again and again
	const key = `slm-columns-reloaded-${count}`;
	let reloaded = false;
	try {
		reloaded = sessionStorage.getItem(key) === '1';
		sessionStorage.setItem(key, '1');
	} catch (e) {
		reloaded = true;
	}
	if (!reloaded && document.querySelector('.pagination')) {
		window.location.reload();
	}
	let timer = null;
	window.addEventListener('resize', () => {
		clearTimeout(timer);
		timer = setTimeout(() => {
			const now = columns();
			if (now >= 2 && now !== stored()) {
				remember(now);
			}
		}, 300);
	});
}

// emptying a search of a page, with the cross of the field or by deleting the text, shows
// everything again at once
function initSearchClear() {
	document.addEventListener('input', e => {
		const input = e.target;
		if (!input.matches || !input.matches('form input[type="search"][name="q"]') || input.value !== '' || input.defaultValue === '') {
			return;
		}
		if (input.form.requestSubmit) {
			input.form.requestSubmit();
		} else {
			input.form.submit();
		}
	});
}

// buttons that copy a text, such as the ID of a game
// copyText puts a text in the clipboard; without HTTPS (a NAS opened by its address) the
// browser has no clipboard API, and a selected field is copied instead. The field goes in the
// container given: in a window (a modal), which keeps the focus inside it
function copyText(text, container = document.body) {
	if (navigator.clipboard && window.isSecureContext) {
		// a browser that refuses it (a permission, a view inside another app) still copies a
		// selected field
		return navigator.clipboard.writeText(text).catch(() => copyBySelection(text, container));
	}
	return copyBySelection(text, container);
}

function copyBySelection(text, container) {
	return new Promise((resolve, reject) => {
		const field = document.createElement('textarea');
		field.value = text;
		field.setAttribute('readonly', '');
		field.style.position = 'fixed';
		field.style.opacity = '0';
		container.appendChild(field);
		field.select();
		const copied = document.execCommand('copy');
		field.remove();
		if (copied) {
			resolve();
		} else {
			reject(new Error('not copied'));
		}
	});
}

// buttons that copy a text, such as the ID of a game, and say so for a moment
function initCopyButtons() {
	document.addEventListener('click', e => {
		const button = e.target.closest('[data-copy]');
		if (!button) {
			return;
		}
		copyText(button.dataset.copy, button.closest('.modal') || document.body).then(() => {
			button.classList.add('is-copied');
			setTimeout(() => button.classList.remove('is-copied'), 1200);
			const label = button.querySelector('[data-copy-label]');
			if (label && button.dataset.copied) {
				const text = label.textContent;
				label.textContent = button.dataset.copied;
				setTimeout(() => {
					label.textContent = text;
				}, 1500);
			}
		}).catch(() => {});
	});
}

// the fields and copy buttons of an address of this site as the browser opens it now: the
// redirect address of OpenID Connect, to give the provider
function initOriginPaths() {
	document.querySelectorAll('[data-origin-path]').forEach(element => {
		const address = window.location.origin + element.dataset.originPath;
		if (element.matches('input')) {
			element.value = address;
		} else {
			element.dataset.copy = address;
		}
	});
}

// Issues: delete the files of a kind of issue that are of no use, after a confirmation
function initIssueDelete() {
	document.querySelectorAll('[data-issue-delete]').forEach(button => button.addEventListener('click', async () => {
		if (!await confirmDialog({ title: button.dataset.confirm, danger: true, confirmLabel: button.textContent.trim() || t('Delete') })) {
			return;
		}
		setButtonBusy(button, true);
		runAsTask(() => postForm('/issues/delete', { kind: button.dataset.issueDelete }))
			.catch(error => {
				setButtonBusy(button, false);
				showFailure(t('Could not delete the files'), error.message);
			});
	}));
}

// Issues: delete one file, after a confirmation; the library is scanned again
function initIssueDeleteFile() {
	document.querySelectorAll('[data-issue-delete-file]').forEach(button => button.addEventListener('click', async () => {
		if (!await confirmDialog({ title: button.dataset.confirm, list: [button.dataset.issueDeleteFile], danger: true, confirmLabel: t('Delete') })) {
			return;
		}
		setButtonBusy(button, true);
		runAsTask(() => postForm('/issues/delete-file', { path: button.dataset.issueDeleteFile }))
			.catch(error => {
				setButtonBusy(button, false);
				showFailure(t('Could not delete the file'), error.message);
			});
	}));
}

// Issues: choose files that are not games to delete, in a window with nothing ticked; a
// confirmation says how many and how much before they go, and the library is scanned again (#197)
function initNonGameChoose() {
	const element = document.getElementById('nonGameChoose');
	const open = document.querySelector('[data-non-game-choose]');
	if (!element || !open) {
		return;
	}
	const list = element.querySelector('[data-non-game-list]');
	const total = element.querySelector('[data-non-game-total]');
	const remove = element.querySelector('[data-non-game-delete]');
	const removeLabel = element.querySelector('[data-non-game-delete-label]');
	const left = element.querySelector('[data-non-game-left]');
	const chosen = () => [...list.querySelectorAll('input[data-path]:checked')];
	const update = () => {
		const files = chosen();
		const size = files.reduce((sum, box) => sum + Number(box.dataset.size), 0);
		const one = files.length === 1;
		total.textContent = files.length ? (one ? t('1 file, %v', formatSize(size)) : t('%v files, %v', files.length, formatSize(size))) : t('Nothing chosen');
		removeLabel.textContent = files.length ? (one ? t('Delete 1 file') : t('Delete %v files', files.length)) : t('Delete');
		remove.disabled = !files.length;
		list.querySelectorAll('input[data-type-all]').forEach(all => {
			const boxes = [...list.querySelectorAll(`input[data-type="${all.dataset.typeAll}"]`)];
			const ticked = boxes.filter(box => box.checked).length;
			all.checked = ticked === boxes.length;
			all.indeterminate = ticked > 0 && ticked < boxes.length;
		});
	};
	const show = data => {
		list.replaceChildren();
		(data.types || []).forEach((group, g) => {
			const head = document.createElement('label');
			head.className = 'non-game-type';
			const all = document.createElement('input');
			all.type = 'checkbox';
			all.className = 'form-check-input';
			all.dataset.typeAll = String(g);
			const name = document.createElement('span');
			name.className = 'fw-semibold';
			name.textContent = group.type;
			const count = document.createElement('span');
			count.className = 'text-body-secondary';
			count.textContent = group.files.length === 1 ? t('1 file') : t('%v files', group.files.length);
			const size = document.createElement('span');
			size.className = 'non-game-size';
			size.textContent = formatSize(group.size);
			head.append(all, name, count, size);
			all.addEventListener('change', () => {
				list.querySelectorAll(`input[data-type="${g}"]`).forEach(box => {
					box.checked = all.checked;
				});
				update();
			});
			list.append(head);
			group.files.forEach(file => {
				const row = document.createElement('label');
				row.className = 'non-game-file';
				const box = document.createElement('input');
				box.type = 'checkbox';
				box.className = 'form-check-input';
				box.dataset.path = file.path;
				box.dataset.size = String(file.size);
				box.dataset.type = String(g);
				box.addEventListener('change', update);
				// the name, and its folder after it, cut short: the whole path in its title
				const path = document.createElement('span');
				path.className = 'non-game-path';
				path.title = file.path;
				const fileName = document.createElement('span');
				fileName.textContent = file.name;
				const folder = document.createElement('span');
				folder.className = 'non-game-folder';
				folder.textContent = file.path.slice(0, Math.max(0, file.path.length - file.name.length - 1));
				path.append(fileName, folder);
				const fileSize = document.createElement('span');
				fileSize.className = 'non-game-size';
				fileSize.textContent = formatSize(file.size);
				row.append(box, path, fileSize);
				list.append(row);
			});
		});
		if (!list.children.length) {
			const none = document.createElement('div');
			none.className = 'text-body-secondary small py-3';
			none.textContent = t('No file can be deleted from here now.');
			list.append(none);
		}
		left.hidden = !data.leftOut;
		left.textContent = t(left.dataset.text, data.leftOut || 0);
		update();
	};
	open.addEventListener('click', () => {
		Modal.getOrCreateInstance(element).show();
		apiFetch('/issues/non-game-files').then(response => readJSON(response).then(json => {
			if (!response.ok) {
				throw new Error((json.globalError && json.globalError.message) || t('Unexpected server response (%v).', response.status));
			}
			show(json);
		})).catch(error => {
			list.replaceChildren();
			insertAlert(list, 'alert-danger', 'bi-exclamation-triangle-fill', t('Could not list the files'), error.message);
		});
	});
	remove.addEventListener('click', async () => {
		const files = chosen();
		if (!files.length) {
			return;
		}
		const size = formatSize(files.reduce((sum, box) => sum + Number(box.dataset.size), 0));
		const name = files[0].closest('.non-game-file').querySelector('.non-game-path > span').textContent;
		const quarantine = element.dataset.nonGameQuarantine === 'true';
		let question;
		if (files.length === 1) {
			question = quarantine
				? t('Move “%v” (%v) to the quarantine? You can put it back from Settings, Quarantine.', name, size)
				: t('Delete “%v” (%v)? It cannot be recovered.', name, size);
		} else {
			question = quarantine
				? t('Move %v files (%v) to the quarantine? You can put them back from Settings, Quarantine.', files.length, size)
				: t('Delete %v files (%v)? This cannot be undone.', files.length, size);
		}
		const listed = files.map(box => ({ name: box.closest('.non-game-file').querySelector('.non-game-path > span').textContent, detail: formatSize(Number(box.dataset.size)) }));
		if (!await confirmDialog({ title: question, list: listed, danger: !quarantine, icon: quarantine ? 'bi-archive' : 'bi-trash3', confirmLabel: removeLabel.textContent })) {
			return;
		}
		setButtonBusy(remove, true);
		const params = new URLSearchParams();
		files.forEach(box => params.append('path', box.dataset.path));
		runAsTask(() => postForm('/issues/delete-non-game', params))
			.then(() => Modal.getOrCreateInstance(element).hide())
			.catch(error => {
				setButtonBusy(remove, false);
				showFailure(t('Could not delete the files'), error.message);
			});
	});
}

// Issues: keep this copy of a duplicate, the library is scanned again
function initIssueKeep() {
	document.querySelectorAll('[data-issue-keep]').forEach(button => button.addEventListener('click', () => {
		setButtonBusy(button, true);
		runAsTask(() => postForm('/issues/keep', { path: button.dataset.issueKeep }))
			.catch(error => {
				setButtonBusy(button, false);
				showFailure(t('Could not keep this copy'), error.message, () => button.click());
			});
	}));
}

// A folder of the library found empty: it is, and the library is scanned again without its games
function initEmptyFolders() {
	document.querySelectorAll('[data-empty-folder]').forEach(button => button.addEventListener('click', () => {
		setButtonBusy(button, true);
		runAsTask(() => postForm('/library/empty-folder', { folder: button.dataset.emptyFolder }))
			.catch(error => {
				setButtonBusy(button, false);
				showFailure(t('Synchronization could not be started.'), error.message, () => button.click());
			});
	}));
}

// The files of a game named as Organize would, from its page (#266): the window asks what changes
// each time it opens, old and new, and the folder of the game can be left as it is
function initTitleRename() {
	const form = document.querySelector('[data-title-rename]');
	if (!form) {
		return;
	}
	const list = form.querySelector('[data-rename-list]');
	const submit = form.querySelector('[type="submit"]');
	const modal = form.closest('.modal');
	const element = (tag, className, text = '') => Object.assign(document.createElement(tag), { className, textContent: text });
	const row = (entry, before) => {
		const item = element('div', 'rename-row');
		if (before) {
			item.append(before);
		}
		const names = element('div', 'rename-names');
		names.append(element('div', `inbox-name${entry.problem ? '' : ' is-old'}`, entry.from));
		const target = element('div', entry.problem ? 'rename-problem' : 'inbox-target');
		const icon = element('span', `bi ${entry.problem ? 'bi-exclamation-triangle' : 'bi-arrow-return-right'}`);
		icon.setAttribute('aria-hidden', 'true');
		target.append(icon, element('div', entry.problem ? '' : 'inbox-name fw-semibold', entry.problem || entry.to));
		names.append(target);
		item.append(names);
		return item;
	};
	const show = result => {
		list.replaceChildren();
		let folder = null;
		if (result.folder) {
			if (!result.folder.problem) {
				folder = Object.assign(element('input', 'form-check-input'), { type: 'checkbox', name: 'folder', checked: true, defaultChecked: true });
				folder.setAttribute('aria-label', t('Folder'));
			}
			list.append(element('div', 'rename-kind', t('Folder')), row(result.folder, folder));
		}
		if (result.files.length) {
			list.append(element('div', 'rename-kind', t('Files')), ...result.files.map(file => row(file)));
		}
		if (!list.childElementCount) {
			list.append(element('p', 'mb-0', t('They have the names of Organize already.')));
		}
		const files = result.files.filter(file => !file.problem).length;
		const update = () => { submit.disabled = files === 0 && !folder?.checked; };
		folder?.addEventListener('change', update);
		update();
	};
	modal.addEventListener('show.bs.modal', () => {
		submit.disabled = true;
		const wait = element('span', 'spinner-border spinner-border-sm text-work');
		wait.setAttribute('role', 'status');
		wait.append(element('span', 'visually-hidden', t('Loading...')));
		list.replaceChildren(wait);
		postForm('/title/rename/preview', { id: form.dataset.titleRename }).then(show)
			.catch(error => list.replaceChildren(row({ from: '', problem: error.message })));
	});
	form.addEventListener('submit', e => {
		e.preventDefault();
		const folder = Boolean(form.elements.folder?.checked);
		setButtonBusy(submit, true);
		runAsTask(() => postForm('/title/rename', { id: form.dataset.titleRename, folder })).then(result => {
			setButtonBusy(submit, false);
			const kept = result.files.concat(result.folder || []).filter(entry => entry.problem);
			if (kept.length) {
				// what kept its name stays on the window, with why
				show({ files: kept });
				showToast('alert-warning', 'bi-exclamation-triangle-fill', t('Not everything could be renamed'), '');
			} else {
				Modal.getOrCreateInstance(modal).hide();
				form.reset();
				showToast('alert-success', 'bi-check-circle-fill', t('Renamed'), '');
			}
			watchSync();
		}).catch(error => {
			setButtonBusy(submit, false);
			showFailure(t('Could not rename the files'), error.message);
		});
	});
}

// A game deleted from its page (#266): what goes is ticked, with what it takes, and for good only
// once it is ticked too
function initTitleDelete() {
	const form = document.querySelector('[data-title-delete]');
	if (!form) {
		return;
	}
	const submit = form.querySelector('[type="submit"]');
	const label = form.querySelector('[data-remove-label]');
	const kinds = [...form.querySelectorAll('[name="kinds"]')];
	const chosen = () => kinds.filter(kind => kind.checked);
	const total = key => chosen().reduce((sum, kind) => sum + Number(kind.dataset[key]), 0);
	const update = () => {
		const files = total('files');
		label.textContent = files === 0 ? t('Delete') : files === 1 ? t('Delete 1 file (%v)', formatSize(total('size'))) : t('Delete %v files (%v)', files, formatSize(total('size')));
		submit.disabled = files === 0 || (form.elements.forever && !form.elements.forever.checked);
	};
	form.addEventListener('change', update);
	update();
	form.addEventListener('submit', e => {
		e.preventDefault();
		const everything = chosen().length === kinds.length;
		const forever = Boolean(form.elements.forever?.checked);
		setButtonBusy(submit, true);
		runAsTask(() => postForm('/title/delete', { id: form.dataset.titleDelete, kinds: chosen().map(kind => kind.value).join(','), files: total('files'), forever }))
			.then(result => {
				const notice = result.failed
					? ['alert-warning', 'bi-exclamation-triangle-fill', t('%v files could not be deleted', result.failed), t('Tasks tells why.')]
					: ['alert-success', 'bi-check-circle-fill', t('Deleted'), t('%v files deleted, %v freed', result.deleted, formatSize(result.freed))];
				Modal.getOrCreateInstance(form.closest('.modal')).hide();
				form.reset();
				if (everything && !result.failed) {
					// nothing of it is left to see here
					toastOnNextPage(...notice);
					window.location.assign('/');
					return;
				}
				setButtonBusy(submit, false);
				update();
				showToast(...notice);
				watchSync();
			})
			.catch(error => {
				setButtonBusy(submit, false);
				update();
				showFailure(t('Could not delete the files'), error.message);
			});
	});
}

// Close SLMW, from its menu: asks first, telling the work it would cut (#266). The answer is the
// page that stays once the app is closed, so it is sent as a form
function initCloseApp() {
	document.querySelectorAll('[data-close-app]').forEach(button => button.addEventListener('click', () => {
		fetch('/close', { cache: 'no-store' }).then(response => readJSON(response).then(json => {
			if (!response.ok) {
				throw new Error((json.globalError && json.globalError.message) || t('Unexpected server response (%v).', response.status));
			}
			return json;
		})).then(async state => {
			if (!await confirmDialog({ title: t('Close SLMW?'), body: state.text, danger: state.cuts, icon: 'bi-power', confirmLabel: t('Close SLMW') })) {
				return;
			}
			const form = document.createElement('form');
			form.method = 'post';
			form.action = '/close';
			form.hidden = true;
			document.body.append(form);
			form.submit();
		}).catch(error => showFailure(t('Could not close SLMW'), error.message, () => button.click()));
	}));
}

const ISSUE_IGNORED_KEY = 'slm_issue_ignored';

// Issues: an issue let be, or listed again (#266): its row leaves, the page counts again without
// it, and a notice offers to undo it
function initIssueIgnore() {
	const fold = document.querySelector('[data-issues-ignored]');
	const send = (path, kind, ignore) => postForm('/issues/ignore', { path, kind, ignore });
	const again = entry => {
		// read once the page is drawn again
		sessionStorage.setItem(ISSUE_IGNORED_KEY, JSON.stringify({ ...entry, at: Date.now() }));
		window.location.reload();
	};
	const last = JSON.parse(sessionStorage.getItem(ISSUE_IGNORED_KEY) || 'null');
	sessionStorage.removeItem(ISSUE_IGNORED_KEY);
	if (last && Date.now() - last.at < 10000) {
		if (fold && last.open) {
			fold.open = true;
		}
		if (last.path) {
			const undo = () => send(last.path, last.kind, 'false').then(() => again({ open: last.open }))
				.catch(error => showFailure(t('Could not show it again'), error.message, undo));
			showToast('alert-success', 'bi-eye-slash', t('Issue ignored'), '', { action: { label: t('Undo'), run: undo } });
		}
	}
	document.querySelectorAll('[data-issue-ignore]').forEach(button => button.addEventListener('click', () => {
		const ignore = button.dataset.ignore !== 'false';
		setButtonBusy(button, true);
		send(button.dataset.issueIgnore, button.dataset.kind, String(ignore)).then(() => {
			button.closest('.item-row').classList.add('is-leaving');
			const entry = ignore ? { path: button.dataset.issueIgnore, kind: button.dataset.kind } : {};
			setTimeout(() => again({ ...entry, open: Boolean(fold?.open) }), reducedMotion() ? 0 : 260);
		}).catch(error => {
			setButtonBusy(button, false);
			showFailure(ignore ? t('Could not ignore the issue') : t('Could not show it again'), error.message, () => button.click());
		});
	}));
}

// an old update kept on purpose, or let go (the page of a game, Issues, Space): the page shows it
// again as it is now (#193)
function initUpdateKeep() {
	document.addEventListener('click', e => {
		const button = e.target.closest('[data-update-keep]');
		if (!button) {
			return;
		}
		setButtonBusy(button, true);
		postForm('/updates/keep', { path: button.dataset.updateKeep, keep: button.dataset.keep })
			.then(() => window.location.reload())
			.catch(error => {
				setButtonBusy(button, false);
				showFailure(button.dataset.keep === 'true' ? t('Could not keep the update') : t('Could not stop keeping the update'), error.message, () => button.click());
			});
	});
}

// a DLC kept on purpose, or let go (Space, the language packs you do not use): the page shows it
// again as it is now (#200)
function initDLCKeep() {
	// the line of Settings leads to the group, which opens
	const target = window.location.hash === '#space-languages' && document.getElementById('space-languages');
	if (target && target.closest('details')) {
		target.closest('details').open = true;
		target.scrollIntoView();
	}
	document.addEventListener('click', e => {
		const button = e.target.closest('[data-dlc-keep]');
		if (!button) {
			return;
		}
		setButtonBusy(button, true);
		postForm('/dlc/keep', { id: button.dataset.dlcKeep, keep: button.dataset.keep })
			.then(() => window.location.reload())
			.catch(error => {
				setButtonBusy(button, false);
				showFailure(button.dataset.keep === 'true' ? t('Could not keep the DLC') : t('Could not stop keeping the DLC'), error.message, () => button.click());
			});
	});
}

// the charts of the history: the values of the day under the pointer
function initHistoryCharts() {
	document.querySelectorAll('.history-charts [data-bs-toggle="pill"]').forEach((button) => {
		button.addEventListener('click', (event) => {
			event.preventDefault();
			Tab.getOrCreateInstance(button).show();
		});
	});
	document.querySelectorAll('[data-history-chart]').forEach((box) => {
		let days;
		try {
			days = JSON.parse(box.dataset.historyChart);
		} catch {
			return;
		}
		const svg = box.querySelector('svg');
		const cursor = box.querySelector('.history-chart-cursor');
		const tip = box.querySelector('.history-chart-tip');
		const labels = Array.from(box.closest('figure').querySelectorAll('[data-series-label]'));
		if (!svg || !cursor || !tip || !days.length) {
			return;
		}
		const show = (event) => {
			const rect = svg.getBoundingClientRect();
			const x = ((event.clientX - rect.left) / rect.width) * 600;
			let day = days[0];
			for (const candidate of days) {
				if (Math.abs(candidate.x - x) < Math.abs(day.x - x)) {
					day = candidate;
				}
			}
			cursor.setAttribute('x1', day.x);
			cursor.setAttribute('x2', day.x);
			cursor.removeAttribute('hidden');
			tip.replaceChildren();
			const date = document.createElement('div');
			date.className = 'fw-semibold';
			date.textContent = day.d;
			tip.append(date);
			day.v.forEach((value, i) => {
				const row = document.createElement('div');
				const dot = labels[i] ? labels[i].querySelector('.chart-dot') : null;
				if (dot) {
					row.append(dot.cloneNode());
					row.append(' ');
				}
				row.append(value);
				tip.append(row);
			});
			tip.hidden = false;
			const left = (day.x / 600) * rect.width;
			const width = tip.offsetWidth;
			tip.style.left = `${Math.min(Math.max(left - width / 2, 0), rect.width - width)}px`;
		};
		const hide = () => {
			cursor.setAttribute('hidden', '');
			tip.hidden = true;
		};
		svg.addEventListener('pointermove', show);
		svg.addEventListener('pointerdown', show);
		svg.addEventListener('pointerleave', hide);
	});
}

// the tune-up: "Review again" scans the library, and while steps are worked out the page
// asks again by itself
function initMaintenance() {
	const button = document.querySelector('[data-maintenance-review]');
	if (button) {
		button.addEventListener('click', () => {
			setButtonBusy(button, true);
			fetch('/maintenance/review', { method: 'POST' })
				.then(() => setTimeout(() => window.location.reload(), 1500))
				.catch(() => {
					setButtonBusy(button, false);
				});
		});
	}
	if (document.querySelector('[data-maintenance-preparing]')) {
		setTimeout(() => {
			if (document.visibilityState === 'visible') {
				window.location.reload();
			} else {
				document.addEventListener('visibilitychange', () => window.location.reload(), { once: true });
			}
		}, 3000);
	}
}

// the copy that stands for a game of several regions, chosen on the page of the game, or the
// suggested one again
function initRegionMain() {
	document.querySelectorAll('[data-region-main]').forEach(button => {
		button.addEventListener('click', () => {
			setButtonBusy(button, true);
			const body = { id: button.dataset.regionMain };
			if (button.dataset.regionSuggested) {
				body.suggested = 'true';
			}
			postForm('/regions/main', body)
				.then(() => window.location.reload())
				.catch(error => {
					setButtonBusy(button, false);
					showFailure(t('Could not choose the main copy'), error.message, () => button.click());
				});
		});
	});
}

function initRegionRemove() {
	document.querySelectorAll('[data-region-remove]').forEach(button => {
		button.addEventListener('click', async () => {
			if (!await confirmDialog({ title: button.dataset.confirmText, danger: true, confirmLabel: button.textContent.trim() })) {
				return;
			}
			setButtonBusy(button, true);
			postForm('/space/regions/remove', { id: button.dataset.regionRemove })
				.then(() => {
					button.closest('.item-row').classList.add('is-removed');
					setTimeout(() => window.location.reload(), 1200);
				})
				.catch(error => {
					setButtonBusy(button, false);
					showFailure(t('Could not delete this copy'), error.message);
				});
		});
	});
}

// Settings > App on your phone: the install prompt of the browser when it offers one
// (Chrome, Edge and Samsung Internet, over HTTPS), the code to open the server on the phone,
// and the guide of the device first. The prompt is caught as soon as the page loads.
let installPrompt = null;
