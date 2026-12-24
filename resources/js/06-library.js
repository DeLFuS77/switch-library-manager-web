// Bulk actions of the lists, collections, ignored types and the SD card planner.
// One of the files joined into resources/static/web.js by scripts/build-js.mjs, in the order of their names.

// showSelectionBar shows or hides the floating bar of a selection; the page keeps room under its
// last row for it
function showSelectionBar(bar, shown) {
	bar.hidden = !shown;
	document.body.classList.toggle('has-selection-bar', shown);
}

function initBulkActions() {
	const toolbar = document.querySelector('.bulk-toolbar[data-bulk-kind]');
	const bar = document.querySelector('[data-bulk-bar]');
	if (!toolbar || !bar) {
		return;
	}
	// the items ignored leave the page hidden: they are not counted
	const items = () => [...document.querySelectorAll('[data-bulk-item]')].filter(item => !item.closest('[hidden]'));
	const selectAll = toolbar.querySelector('[data-bulk-select-all]');
	const button = bar.querySelector('[data-bulk-ignore]');
	const count = bar.querySelector('[data-bulk-count]');

	const update = () => {
		const all = items();
		const selected = all.filter(item => item.checked).length;
		count.textContent = selected;
		showSelectionBar(bar, selected > 0);
		selectAll.checked = selected > 0 && selected === all.length;
		selectAll.indeterminate = selected > 0 && selected < all.length;
	};

	document.addEventListener('change', e => {
		if (e.target.matches('[data-bulk-item]')) {
			update();
		}
	});
	document.addEventListener('slm:selection-changed', update);
	selectAll.addEventListener('change', () => {
		items().forEach(item => item.checked = selectAll.checked);
		update();
	});
	bar.querySelector('[data-bulk-clear]').addEventListener('click', () => {
		items().forEach(item => item.checked = false);
		update();
		selectAll.focus();
	});

	button.addEventListener('click', () => {
		const entries = items().filter(item => item.checked).map(item => ({ id: item.value, element: ignoreItem(item) }));
		ignoreInPlace(toolbar.dataset.bulkKind, entries, button).then(update);
	});
	update();
}

// selection of games in the library, for actions on several games at once
function initLibraryBulk() {
	const toolbar = document.querySelector('.library-bulk');
	if (!toolbar) {
		return;
	}
	const items = [...document.querySelectorAll('[data-library-item]')];
	const count = toolbar.querySelector('[data-library-count]');
	const collection = toolbar.querySelector('[data-library-collection]');
	const selected = () => items.filter(item => item.checked).map(item => item.value);
	const update = () => {
		const ids = selected();
		count.textContent = ids.length;
		showSelectionBar(toolbar, ids.length > 0);
		// the boxes of the other cards show while selecting
		document.querySelector('.game-grid')?.classList.toggle('is-selecting', ids.length > 0);
		items.forEach(item => item.closest('.game-card')?.classList.toggle('is-selected', item.checked));
	};
	items.forEach(item => {
		item.addEventListener('change', update);
		// the card is a link: the checkbox must not open the game
		item.addEventListener('click', e => e.stopPropagation());
	});
	toolbar.querySelector('[data-library-all]').addEventListener('click', () => {
		items.forEach(item => item.checked = true);
		update();
	});
	toolbar.querySelector('[data-library-none]').addEventListener('click', () => {
		const first = items.find(item => item.checked);
		items.forEach(item => item.checked = false);
		update();
		// the bar is gone: the focus goes back to the games
		if (first) {
			first.focus();
		}
	});
	toolbar.querySelectorAll('[data-library-action]').forEach(button => {
		button.addEventListener('click', () => {
			const action = button.dataset.libraryAction;
			const params = new URLSearchParams();
			selected().forEach(id => params.append('id', id));
			let url = '/collections';
			if (action === 'ignore') {
				url = '/ignore';
				params.append('kind', 'update');
				params.append('ignored', 'true');
			} else {
				const name = collection.value.trim();
				if (!name) {
					collection.focus();
					return;
				}
				params.append('name', name);
				params.append('action', action);
			}
			setButtonBusy(button, true);
			postForm(url, params).then(() => {
				window.location.reload();
			}).catch(error => {
				setButtonBusy(button, false);
				const what = { add: t('Could not add the games to the collection'), remove: t('Could not take the games out of the collection'), ignore: t('Could not ignore the updates') }[action];
				showFailure(what, error.message, () => button.click());
			});
		});
	});
	update();
}

// the collections of a game, on its page: ticked and unticked in place, a new one added to the
// list; the button says how many the game is in
function initCollections() {
	const form = document.querySelector('[data-collections]');
	if (!form) {
		return;
	}
	const id = form.dataset.collections;
	const label = form.closest('.dropdown').querySelector('.action-label');
	const name = label ? label.textContent.replace(/\s*\(\d+\)$/, '') : '';
	const recount = () => {
		const ticked = form.querySelectorAll('[data-collection-toggle]:checked').length;
		if (label) {
			label.textContent = ticked ? `${name} (${ticked})` : name;
		}
	};
	const send = (collection, add) => {
		const params = new URLSearchParams({ id, name: collection, action: add ? 'add' : 'remove' });
		return postForm('/collections', params).catch(error => {
			showFailure(add ? t('Could not add the game to the collection') : t('Could not take the game out of the collection'), error.message);
			throw error;
		});
	};
	const bind = toggle => toggle.addEventListener('change', () => {
		toggle.disabled = true;
		send(toggle.value, toggle.checked).then(() => recount(), () => {
			toggle.checked = !toggle.checked;
		}).finally(() => {
			toggle.disabled = false;
		});
	});
	form.querySelectorAll('[data-collection-toggle]').forEach(bind);
	form.addEventListener('submit', e => {
		e.preventDefault();
		const input = form.querySelector('[data-collection-new]');
		const collection = input.value.trim();
		if (!collection) {
			return;
		}
		const existing = [...form.querySelectorAll('[data-collection-toggle]')].find(toggle => toggle.value === collection);
		if (existing) {
			if (!existing.checked) {
				existing.checked = true;
				existing.dispatchEvent(new Event('change'));
			}
			input.value = '';
			return;
		}
		const button = form.querySelector('[type="submit"]');
		setButtonBusy(button, true);
		send(collection, true).then(() => {
			// the new collection joins the list, ticked
			const row = document.createElement('div');
			row.className = 'form-check';
			const toggle = document.createElement('input');
			toggle.className = 'form-check-input';
			toggle.type = 'checkbox';
			toggle.id = 'collection-new-' + Date.now();
			toggle.value = collection;
			toggle.checked = true;
			toggle.dataset.collectionToggle = '';
			const text = document.createElement('label');
			text.className = 'form-check-label';
			text.htmlFor = toggle.id;
			text.textContent = collection;
			row.append(toggle, text);
			const group = input.closest('.input-group');
			group.before(row);
			group.classList.add('mt-2');
			bind(toggle);
			input.value = '';
			recount();
		}, () => {}).finally(() => setButtonBusy(button, false));
	});
}

// nameInCase writes a name in capitals, in small letters, with each word in capitals or only the
// first one. Roman numerals stay (Final Quest VII), and so do the words with capitals of their own
// (NieR) and the short ones in capitals or with numbers (HD, 2K25), taken as initials, unless the
// whole name is in capitals, which tells nothing of them. A longer word in capitals is written as
// the rest (10 Second Run RETURNS).
function nameInCase(name, style, lang) {
	const upper = text => text.toLocaleUpperCase(lang);
	const lower = text => text.toLocaleLowerCase(lang);
	if (style === 'upper') {
		return upper(name);
	}
	if (style === 'lower') {
		return lower(name);
	}
	const shouting = name === upper(name);
	let first = true;
	return name.replace(/[\p{L}\p{N}][\p{L}\p{M}\p{N}'\u2019]*/gu, word => {
		const start = first;
		first = false;
		if (/^[IVX]+$/.test(word) && !(start && word.length === 1)) {
			return word;
		}
		const letters = Array.from(word);
		const own = !shouting && letters.slice(1).some(letter => letter !== lower(letter));
		const long = word === upper(word) && !/\p{N}/u.test(word) && letters.filter(letter => /\p{L}/u.test(letter)).length > 3;
		if (own && !long) {
			return word;
		}
		const rest = lower(letters.slice(1).join(''));
		return (style === 'title' || start ? upper(letters[0]) : lower(letters[0])) + rest;
	});
}

// the name, cover and description of a game changed by hand, on its page: the page is loaded
// again with them, and says so once there
const TITLE_EDIT_KEY = 'slm-title-edit';

function initTitleEdit() {
	try {
		const done = sessionStorage.getItem(TITLE_EDIT_KEY);
		sessionStorage.removeItem(TITLE_EDIT_KEY);
		if (done) {
			showToast('alert-success', 'bi-check-circle-fill', done, '');
		}
	} catch (e) {
		// no storage: the page shows the change all the same
	}
	const form = document.querySelector('[data-title-edit]');
	if (!form) {
		return;
	}
	const url = '/api/titles/' + form.dataset.titleEdit + '/override';
	const error = form.querySelector('[data-title-edit-error]');
	const preview = form.querySelector('[data-title-edit-preview]');
	const file = form.querySelector('[data-title-edit-file]');
	const address = form.querySelector('[data-title-edit-url]');
	const removeCover = form.querySelector('[data-title-edit-remove-cover]');
	const originalCover = form.querySelector('[data-title-edit-original-cover]');
	const reset = form.querySelector('[data-title-edit-reset]');
	const frame = form.querySelector('[data-title-edit-frame]');
	const cropButton = form.querySelector('[data-title-edit-crop]');
	const cropFields = {
		x: form.querySelector('[data-title-edit-crop-x]'),
		y: form.querySelector('[data-title-edit-crop-y]'),
		size: form.querySelector('[data-title-edit-crop-size]'),
		fit: form.querySelector('[data-title-edit-crop-fit]')
	};
	const shown = preview.getAttribute('src');
	const buttons = () => form.querySelectorAll('button');
	let pressed = null;
	const fail = message => {
		form.querySelector('[data-title-edit-message]').textContent = message;
		error.hidden = false;
		buttons().forEach(button => button.disabled = false);
		setButtonBusy(pressed, false);
	};
	const send = (method, body, message, button) => {
		error.hidden = true;
		buttons().forEach(other => other.disabled = true);
		pressed = button || null;
		setButtonBusy(pressed, true);
		apiFetch(url, { method, body }).then(response => readJSON(response).then(json => {
			if (!response.ok) {
				throw new Error((json.globalError && json.globalError.message) || t('Unexpected server response (%v).', response.status));
			}
			try {
				sessionStorage.setItem(TITLE_EDIT_KEY, message);
			} catch (e) {
				// shown without the notice
			}
			window.location.reload();
		})).catch(e => fail(e.message || t('Could not reach the server.')));
	};

	// the letters of the name; an empty one starts from the original
	const nameField = form.querySelector('#titleEditName');
	form.querySelectorAll('[data-name-case]').forEach(button => button.addEventListener('click', () => {
		nameField.value = nameInCase(nameField.value.trim() || nameField.placeholder, button.dataset.nameCase, document.documentElement.lang || undefined);
	}));

	// the crop chosen for the cover shown, sent with it; a new image starts without one
	const editElement = form.closest('.modal');
	const setCrop = crop => {
		cropFields.x.value = crop && !crop.fit ? crop.x.toFixed(6) : '';
		cropFields.y.value = crop && !crop.fit ? crop.y.toFixed(6) : '';
		cropFields.size.value = crop && !crop.fit ? crop.size.toFixed(6) : '';
		cropFields.fit.value = crop && crop.fit ? 'true' : '';
		showCoverCrop(frame, preview, crop);
	};
	// the crop takes the place of Edit while it is open, and Edit comes back with it
	const crop = name => {
		const source = preview.getAttribute('src');
		editElement.addEventListener('hidden.bs.modal', () => {
			cropCover(source, name).then(chosen => {
				if (chosen) {
					setCrop(chosen);
				}
				Modal.getOrCreateInstance(editElement).show();
			});
		}, { once: true });
		Modal.getOrCreateInstance(editElement).hide();
	};
	cropButton.addEventListener('click', () => crop(''));

	// an image pasted, in Edit or in the search of the eShop, is taken as one uploaded
	const useFile = chosen => {
		const list = new DataTransfer();
		list.items.add(chosen);
		file.files = list.files;
		file.dispatchEvent(new Event('change'));
	};
	const useAddress = value => {
		address.value = value;
		address.dispatchEvent(new Event('input'));
		crop('');
	};
	const pasted = e => {
		const item = Array.from((e.clipboardData && e.clipboardData.items) || []).find(entry => entry.kind === 'file' && /^image\/(png|jpeg|gif)$/.test(entry.type));
		if (!item) {
			return false;
		}
		e.preventDefault();
		pastedImage(item.getAsFile()).then(useFile);
		return true;
	};
	form.addEventListener('paste', pasted);
	initCoverSearch(form, { useAddress, pasted });

	file.addEventListener('change', () => {
		const chosen = file.files[0];
		if (!chosen) {
			return;
		}
		address.value = '';
		removeCover.value = 'false';
		if (chosen.size > 5 * 1024 * 1024) {
			fail(t('The cover is too large: at most 5 MB and 6000 pixels a side.'));
			file.value = '';
			return;
		}
		error.hidden = true;
		// a data address: the policy of the pages shows no other kind of local image
		const reader = new FileReader();
		reader.onload = () => {
			setCrop(null);
			preview.src = reader.result;
			cropButton.hidden = false;
			crop(chosen.name);
		};
		reader.readAsDataURL(chosen);
	});
	address.addEventListener('input', () => {
		const value = address.value.trim();
		if (value) {
			file.value = '';
			removeCover.value = 'false';
		}
		// encoded as an address, keeping the escapes it already has: only an https image
		setCrop(null);
		preview.src = value.startsWith('https://') ? encodeURI(value).replace(/%25([0-9A-Fa-f]{2})/g, '%$1') : shown;
	});
	// an address written is cropped once it is complete
	address.addEventListener('change', () => {
		if (address.value.trim().startsWith('https://')) {
			crop('');
		}
	});
	preview.addEventListener('error', () => {
		if (preview.getAttribute('src') !== shown) {
			preview.src = shown;
		}
	});
	if (originalCover) {
		originalCover.addEventListener('click', () => {
			file.value = '';
			address.value = '';
			removeCover.value = 'true';
			setCrop(null);
			preview.src = form.dataset.originalCover;
		});
	}
	if (reset) {
		reset.addEventListener('click', async () => {
			if (await confirmDialog({ title: reset.dataset.confirmText, danger: true, confirmLabel: reset.textContent.trim() })) {
				send('DELETE', null, t('Back to the original'), reset);
			}
		});
	}
	form.addEventListener('submit', e => {
		e.preventDefault();
		const body = new FormData(form);
		if (!file.files.length) {
			body.delete('cover');
		}
		send('POST', body, t('Saved!'), e.submitter || form.querySelector('[type="submit"]'));
	});
}

// the crop of a cover, as in NXPress: the square stays where it is and the image is moved and
// zoomed under it (dragged, the wheel, the slider, the arrows and + and -); Fit whole takes the
// whole image on white. It answers the part chosen in parts of the image (see CoverCrop), or null
// when it is closed without one. The images of the eShop come from elsewhere: the preview is drawn
// by the browser with the same image, never read back, so any image can be cropped.
const CROP_STAGE = 340;
const CROP_BOX = 280;
const CROP_PREVIEW = 160;

function cropCover(source, name) {
	const element = document.querySelector('[data-cover-crop]');
	if (!element) {
		return Promise.resolve(null);
	}
	const modal = Modal.getOrCreateInstance(element);
	const stage = element.querySelector('[data-cover-crop-stage]');
	const image = element.querySelector('[data-cover-crop-image]');
	const preview = element.querySelector('[data-cover-crop-preview]');
	const shown = element.querySelector('[data-cover-crop-shown]');
	const zoomer = element.querySelector('[data-cover-crop-zoom]');
	const fitButton = element.querySelector('[data-cover-crop-fit]');
	const resetButton = element.querySelector('[data-cover-crop-reset]');
	const useButton = element.querySelector('[data-cover-crop-use]');
	const label = element.querySelector('[data-cover-crop-name]');
	// the stage is smaller on a phone: everything is measured on it as drawn
	const size = () => stage.getBoundingClientRect().width || CROP_STAGE;
	return new Promise(resolve => {
		let width = 0, height = 0, base = 1, zoom = 1, x = 0, y = 0, fit = false, drag = null, answer = null;
		const k = () => size() / CROP_STAGE;
		const box = () => CROP_BOX * k();
		const off = () => (size() - box()) / 2;
		const scale = () => base * zoom;
		const draw = () => {
			const ratio = CROP_PREVIEW / box();
			if (fit) {
				const s = CROP_PREVIEW / Math.max(width, height);
				Object.assign(shown.style, { width: width * s + 'px', height: height * s + 'px', left: (CROP_PREVIEW - width * s) / 2 + 'px', top: (CROP_PREVIEW - height * s) / 2 + 'px' });
			} else {
				const s = scale() * ratio;
				Object.assign(shown.style, { width: width * s + 'px', height: height * s + 'px', left: (x - off()) * ratio + 'px', top: (y - off()) * ratio + 'px' });
			}
			preview.classList.toggle('is-fit', fit);
			stage.classList.toggle('is-fit', fit);
		};
		const update = () => {
			if (!width) {
				return;
			}
			if (fit) {
				const s = box() / Math.max(width, height);
				image.style.transform = `translate(${off() + (box() - width * s) / 2}px, ${off() + (box() - height * s) / 2}px) scale(${s})`;
			} else {
				const s = scale();
				// the square never shows outside the image
				x = Math.min(off(), Math.max(off() + box() - width * s, x));
				y = Math.min(off(), Math.max(off() + box() - height * s, y));
				image.style.transform = `translate(${x}px, ${y}px) scale(${s})`;
			}
			draw();
		};
		const reset = () => {
			fit = false;
			zoom = 1;
			zoomer.value = 1;
			base = box() / Math.min(width, height);
			x = off() + (box() - width * base) / 2;
			y = off() + (box() - height * base) / 2;
			update();
		};
		const zoomTo = value => {
			const before = scale(), center = off() + box() / 2;
			const ix = (center - x) / before, iy = (center - y) / before;
			zoom = Math.min(4, Math.max(1, value));
			zoomer.value = zoom;
			fit = false;
			x = center - ix * scale();
			y = center - iy * scale();
			update();
		};
		stage.onpointerdown = e => {
			if (!fit && width) {
				drag = { px: e.clientX, py: e.clientY, x, y };
				stage.setPointerCapture(e.pointerId);
			}
		};
		stage.onpointermove = e => {
			if (drag) {
				x = drag.x + e.clientX - drag.px;
				y = drag.y + e.clientY - drag.py;
				update();
			}
		};
		stage.onpointerup = stage.onpointercancel = () => drag = null;
		stage.onwheel = e => {
			e.preventDefault();
			zoomTo(zoom * (e.deltaY < 0 ? 1.1 : 1 / 1.1));
		};
		stage.onkeydown = e => {
			const step = { ArrowLeft: [10, 0], ArrowRight: [-10, 0], ArrowUp: [0, 10], ArrowDown: [0, -10] }[e.key];
			if (step && !fit) {
				x += step[0];
				y += step[1];
				update();
				e.preventDefault();
			} else if (e.key === '+' || e.key === '=') {
				zoomTo(zoom * 1.1);
				e.preventDefault();
			} else if (e.key === '-') {
				zoomTo(zoom / 1.1);
				e.preventDefault();
			}
		};
		zoomer.oninput = () => zoomTo(+zoomer.value);
		fitButton.onclick = () => {
			fit = true;
			update();
		};
		resetButton.onclick = reset;
		useButton.onclick = () => {
			if (fit) {
				answer = { fit: true };
			} else {
				const s = scale();
				answer = { x: (off() - x) / s / width, y: (off() - y) / s / height, size: box() / s / width, fit: false };
			}
			modal.hide();
		};
		element.addEventListener('hidden.bs.modal', () => {
			stage.onpointerdown = stage.onpointermove = stage.onwheel = stage.onkeydown = null;
			resolve(answer);
		}, { once: true });
		element.addEventListener('shown.bs.modal', () => {
			if (width) {
				reset();
			}
			stage.focus();
		}, { once: true });
		image.onload = () => {
			width = image.naturalWidth;
			height = image.naturalHeight;
			label.textContent = (name ? name + ' · ' : '') + width + '×' + height;
			useButton.disabled = false;
			reset();
		};
		image.onerror = () => {
			label.textContent = t('The image could not be shown: it is kept as it is.');
		};
		useButton.disabled = true;
		label.textContent = '';
		// the same image again loads again, so it is shown as it is
		image.removeAttribute('src');
		shown.removeAttribute('src');
		image.src = source;
		shown.src = source;
		modal.show();
	});
}

// showCoverCrop shows a cover as a crop leaves it, in a square frame: the part chosen, or the
// whole image on white; without a crop, as it is
function showCoverCrop(frame, image, crop) {
	frame.classList.toggle('is-cropped', !!crop && !crop.fit);
	frame.classList.toggle('is-fit', !!crop && crop.fit);
	if (!crop || crop.fit) {
		image.style.width = image.style.height = image.style.left = image.style.top = '';
		return;
	}
	const apply = () => {
		const ratio = image.naturalHeight / image.naturalWidth;
		Object.assign(image.style, {
			width: 100 / crop.size + '%',
			height: 100 * ratio / crop.size + '%',
			left: -100 * crop.x / crop.size + '%',
			top: -100 * crop.y * ratio / crop.size + '%'
		});
	};
	if (image.complete && image.naturalWidth) {
		apply();
	} else {
		image.addEventListener('load', apply, { once: true });
	}
}

// pastedImage names an image pasted from the clipboard, and makes one too large for a cover (a
// screenshot of a big screen in PNG) a JPEG of at most 2000 pixels a side, as a cover needs no more
function pastedImage(image) {
	const named = blob => new File([blob], 'pasted.' + (blob.type === 'image/jpeg' ? 'jpg' : blob.type.split('/')[1]), { type: blob.type });
	if (image.size <= 5 * 1024 * 1024) {
		return Promise.resolve(named(image));
	}
	return createImageBitmap(image).then(bitmap => {
		const scale = Math.min(1, 2000 / Math.max(bitmap.width, bitmap.height));
		const canvas = document.createElement('canvas');
		canvas.width = Math.round(bitmap.width * scale);
		canvas.height = Math.round(bitmap.height * scale);
		canvas.getContext('2d').drawImage(bitmap, 0, 0, canvas.width, canvas.height);
		return new Promise(resolve => canvas.toBlob(blob => resolve(named(blob)), 'image/jpeg', 0.9));
	}).catch(() => named(image));
}

// the cover of a game found in the eShop of Europe by its name, from Edit: the window of the
// search takes the place of Edit while it is open, and Edit comes back with the image chosen
function initCoverSearch(form, edit) {
	const element = document.querySelector('[data-cover-search]');
	const open = form.querySelector('[data-cover-search-open]');
	if (!element || !open) {
		return;
	}
	const editElement = form.closest('.modal');
	const editModal = Modal.getOrCreateInstance(editElement);
	const modal = Modal.getOrCreateInstance(element);
	const search = element.querySelector('[data-cover-search-form]');
	const query = element.querySelector('[data-cover-search-query]');
	const switch2 = element.querySelector('[data-cover-search-switch2]');
	const status = element.querySelector('[data-cover-search-status]');
	const results = element.querySelector('[data-cover-search-results]');
	const web = element.querySelector('[data-cover-search-web]');
	const use = element.querySelector('[data-cover-search-use]');
	let chosen = '';
	let searched = false;
	// what to do in Edit once it is shown again
	let then = null;
	// the same search of the web the server gives, before any search is made
	const webAddress = () => {
		const console = switch2.checked ? 'Switch 2' : 'Switch';
		const name = query.value.replace(/\s*[[(][^\])]*[\])]/g, ' ').trim() || 'Nintendo ' + console;
		return 'https://duckduckgo.com/?' + new URLSearchParams({ q: name + ' ' + console + ' cover', ia: 'images', iax: 'images' });
	};
	const choose = (button, image) => {
		results.querySelectorAll('.cover-search-hit').forEach(hit => {
			hit.classList.toggle('is-chosen', hit === button);
			hit.setAttribute('aria-pressed', hit === button ? 'true' : 'false');
		});
		chosen = image;
		use.disabled = !chosen;
	};
	const finish = action => {
		then = action;
		modal.hide();
	};
	const run = () => {
		const name = query.value.trim();
		chosen = '';
		use.disabled = true;
		results.replaceChildren();
		status.className = 'small mb-2 text-body-secondary';
		if (!name) {
			status.textContent = t('Write the name of the game.');
			return;
		}
		status.textContent = t('Searching…');
		const button = search.querySelector('button');
		setButtonBusy(button, true);
		postForm('/api/eshop/search', { q: name, switch2: switch2.checked ? 'true' : 'false' }).then(json => {
			web.href = json.web || webAddress();
			const games = json.games || [];
			status.textContent = games.length ? t('%v games found: pick the cover and use it.', games.length) : t('No game found with that name. Try another name, without Switch 2 only, or search the web.');
			games.forEach(game => {
				const hit = document.createElement('button');
				hit.type = 'button';
				hit.className = 'cover-search-hit';
				hit.setAttribute('aria-pressed', 'false');
				const image = document.createElement('img');
				image.alt = '';
				image.loading = 'lazy';
				image.referrerPolicy = 'no-referrer';
				image.addEventListener('error', () => hit.classList.add('is-broken'));
				image.src = game.image;
				const title = document.createElement('span');
				title.textContent = game.title;
				const systems = document.createElement('small');
				systems.textContent = (game.systems || []).join(' · ');
				hit.append(image, title, systems);
				hit.addEventListener('click', () => choose(hit, game.image));
				hit.addEventListener('dblclick', () => finish(() => edit.useAddress(game.image)));
				results.append(hit);
			});
		}).catch(e => {
			status.className = 'small mb-2 text-danger-emphasis';
			status.textContent = e.message || t('Could not reach the server.');
		}).finally(() => {
			setButtonBusy(button, false);
		});
	};

	web.href = webAddress();
	query.addEventListener('input', () => web.href = webAddress());
	switch2.addEventListener('change', () => {
		web.href = webAddress();
		if (searched) {
			run();
		}
	});
	search.addEventListener('submit', e => {
		e.preventDefault();
		searched = true;
		run();
	});
	use.addEventListener('click', () => finish(() => edit.useAddress(chosen)));
	// an image pasted in the search goes to Edit, which shows it
	element.addEventListener('paste', e => {
		const item = Array.from((e.clipboardData && e.clipboardData.items) || []).find(entry => entry.kind === 'file' && /^image\/(png|jpeg|gif)$/.test(entry.type));
		if (item) {
			e.preventDefault();
			const image = item.getAsFile();
			finish(() => edit.pasted({ clipboardData: { items: [{ kind: 'file', type: image.type, getAsFile: () => image }] }, preventDefault() {} }));
		}
	});
	// Edit gives its place to the search, and takes it back when the search closes
	open.addEventListener('click', () => {
		editElement.addEventListener('hidden.bs.modal', () => modal.show(), { once: true });
		editModal.hide();
	});
	element.addEventListener('shown.bs.modal', () => {
		if (!searched) {
			searched = true;
			run();
		}
		query.focus();
	});
	element.addEventListener('hidden.bs.modal', () => {
		const action = then;
		then = null;
		if (action) {
			editElement.addEventListener('shown.bs.modal', action, { once: true });
		}
		editModal.show();
	});
}

// ignore a type of file listed in Issues: the library is scanned again without them
function initIgnoreTypes() {
	document.querySelectorAll('[data-ignore-type]').forEach(button => {
		button.addEventListener('click', () => {
			setButtonBusy(button, true);
			postForm('/issues/ignore-type', { type: button.dataset.ignoreType }).then(() => {
				showSyncAlert();
				watchSync();
			}).catch(error => {
				setButtonBusy(button, false);
				showFailure(t('Could not ignore this type of file'), error.message, () => button.click());
			});
		});
	});
}

// the SD card planner: totals of the chosen games, download of the list and copy
function initSdPlanner() {
	const summary = document.querySelector('[data-sd-usable]');
	if (!summary) {
		return;
	}
	const usable = Number(summary.dataset.sdUsable);
	const games = [...document.querySelectorAll('[data-sd-game]')];
	const chosen = () => games.filter(game => game.checked);
	// the chosen games the page does not list count too
	const hiddenCount = Number(summary.dataset.sdHiddenCount || 0);
	const hiddenSize = Number(summary.dataset.sdHiddenSize || 0);
	const update = () => {
		const total = chosen().reduce((sum, game) => sum + Number(game.dataset.size), hiddenSize);
		summary.querySelector('[data-sd-count]').textContent = chosen().length + hiddenCount;
		summary.querySelector('[data-sd-total]').textContent = summary.dataset.sdTemplate.replace('%v', formatSize(total)).replace('%v', formatSize(usable));
		const bar = summary.querySelector('[data-sd-bar]');
		const pct = Math.min(100, usable > 0 ? total * 100 / usable : 100);
		bar.style.width = pct + '%';
		bar.parentElement.setAttribute('aria-valuenow', Math.round(pct));
		// amber when the card is nearly full, red only when the games do not fit
		bar.classList.toggle('is-near', total <= usable && pct >= 90);
		bar.classList.toggle('bg-danger', total > usable);
		summary.querySelector('[data-sd-over]').hidden = total <= usable;
	};
	games.forEach(game => game.addEventListener('change', update));
	update();

	const form = document.querySelector('[data-sd-copy]');
	if (!form) {
		return;
	}
	const params = () => {
		const values = new URLSearchParams();
		chosen().forEach(game => values.append('id', game.value));
		document.querySelectorAll('[data-sd-hidden]').forEach(hidden => values.append('id', hidden.value));
		if (form.dataset.sdDlc) {
			values.append('dlc', '1');
		}
		return values;
	};
	form.querySelector('[data-sd-download]').addEventListener('click', () => {
		// a form post, so the browser downloads the file
		const download = document.createElement('form');
		download.method = 'post';
		download.action = '/sd/list.txt';
		params().forEach((value, key) => {
			const input = document.createElement('input');
			input.type = 'hidden';
			input.name = key;
			input.value = value;
			download.appendChild(input);
		});
		document.body.appendChild(download);
		download.submit();
		download.remove();
	});
	form.addEventListener('submit', e => {
		e.preventDefault();
		const values = params();
		values.append('target', form.elements.target.value);
		const button = form.querySelector('[type=submit]');
		setButtonBusy(button, true);
		runAsTask(() => postForm('/sd/copy', values)).catch(error => {
			setButtonBusy(button, false);
			showFailure(t('Could not start the copy to the SD card'), error.message);
		});
	});
}


// how the game goes for the user, on its page: the state and the stars are kept at once, the
// note with its button
function initPlay() {
	const form = document.querySelector('[data-play]');
	if (!form) {
		return;
	}
	const button = form.querySelector('button[type="submit"]');
	const note = form.querySelector('textarea[name="note"]');
	let savedNote = note.value;
	const save = () => {
		const data = new FormData(form);
		const params = { id: form.dataset.play, status: data.get('status') || '', rating: data.get('rating') || '0', note: note.value };
		return postForm('/play', params).then(() => {
			savedNote = note.value;
			// what is kept is no longer a change a reload would lose
			note.defaultValue = note.value;
			form.querySelectorAll('input[type="radio"]').forEach(input => {
				input.defaultChecked = input.checked;
			});
			button.disabled = true;
			showToast('text-bg-success', 'bi-check-circle-fill', form.dataset.saved, '');
		}).catch(error => {
			// what is sent is the whole state: sending it again is safe
			showFailure(t('Could not save how the game goes'), error.message, save);
		});
	};
	form.addEventListener('change', e => {
		if (e.target.name === 'status' || e.target.name === 'rating') {
			save();
		}
	});
	note.addEventListener('input', () => {
		button.disabled = note.value === savedNote;
	});
	form.addEventListener('submit', e => {
		e.preventDefault();
		save();
	});
}

// smart collections: the filters shown kept under a name, and deleted
function initSmartCollections() {
	const row = document.querySelector('[data-smart-collections]');
	if (!row) {
		return;
	}
	const save = row.querySelector('[data-smart-save]');
	if (save) {
		save.addEventListener('click', () => {
			const name = window.prompt(row.dataset.askName, '');
			if (!name || !name.trim()) {
				return;
			}
			setButtonBusy(save, true);
			postForm('/smart-collections', { name: name.trim(), query: window.location.search })
				.then(() => window.location.reload())
				.catch(error => {
					setButtonBusy(save, false);
					showFailure(t('Could not save the smart collection'), error.message);
				});
		});
	}
	row.querySelectorAll('[data-smart-delete]').forEach(button => button.addEventListener('click', async () => {
		const name = button.dataset.smartDelete;
		if (!await confirmDialog({ title: row.dataset.askDelete.replace('%v', name), danger: true, confirmLabel: t('Delete') })) {
			return;
		}
		setButtonBusy(button, true);
		postForm('/smart-collections', { name, action: 'delete' })
			.then(() => window.location.reload())
			.catch(error => {
				setButtonBusy(button, false);
				showFailure(t('Could not delete the smart collection'), error.message);
			});
	}));
}

// the activity page: filter the rows by user, kind of action and text, in the browser
function initActivityFilter() {
	const box = document.querySelector('[data-activity-filters]');
	if (!box) {
		return;
	}
	const search = box.querySelector('[data-activity-search]');
	const userSel = box.querySelector('[data-activity-user]');
	const actionSel = box.querySelector('[data-activity-action]');
	const failed = box.querySelector('[data-activity-failed]');
	const items = [...document.querySelectorAll('[data-activity-row], [data-activity-day]')];
	const empty = document.querySelector('[data-activity-empty]');
	// the quick filter of the failed sign-ins stays in the address, also after a reload
	const params = new URLSearchParams(window.location.search);
	if (failed && params.get('failed') === '1') {
		failed.setAttribute('aria-pressed', 'true');
		failed.classList.add('active');
	}
	const apply = () => {
		const text = search.value.trim().toLowerCase();
		const user = userSel.value;
		const action = actionSel.value;
		const onlyFailed = failed && failed.getAttribute('aria-pressed') === 'true';
		let shown = 0;
		// a day heading shows while one of its rows does
		let day = null;
		let dayShown = false;
		const closeDay = () => {
			if (day) {
				day.hidden = !dayShown;
			}
		};
		items.forEach(item => {
			if (item.hasAttribute('data-activity-day')) {
				closeDay();
				day = item;
				dayShown = false;
				return;
			}
			const ok = (!user || item.dataset.user === user) && (!action || item.dataset.action === action) && (!onlyFailed || item.hasAttribute('data-failed')) && (!text || item.textContent.toLowerCase().includes(text));
			item.hidden = !ok;
			if (ok) {
				shown++;
				dayShown = true;
			}
		});
		closeDay();
		if (empty) {
			empty.classList.toggle('d-none', shown > 0);
		}
	};
	[search, userSel, actionSel].forEach(el => {
		el.addEventListener('input', apply);
		el.addEventListener('change', apply);
	});
	if (failed) {
		failed.addEventListener('click', () => {
			const on = failed.getAttribute('aria-pressed') !== 'true';
			failed.setAttribute('aria-pressed', String(on));
			failed.classList.toggle('active', on);
			const url = new URL(window.location.href);
			if (on) {
				url.searchParams.set('failed', '1');
			} else {
				url.searchParams.delete('failed');
			}
			history.replaceState(history.state, '', url);
			apply();
		});
	}
	apply();
}

// the recommendations of the Library and the Missing games, folded on one line: opened, they stay
// open on the next pages (the cookie slm-recs, read by the server)
function initRecommendationsFold() {
	document.querySelectorAll('[data-rec-fold]').forEach(fold => {
		fold.addEventListener('toggle', () => {
			document.cookie = fold.open ? 'slm-recs=open; path=/; max-age=31536000; SameSite=Lax' : 'slm-recs=; path=/; max-age=0; SameSite=Lax';
		});
	});
}

// the panel of filters of the Library fits in the window under its button, so its foot (the games
// left, Clear filters) is in sight and the choices scroll inside it
function initFilterPanelRoom() {
	document.addEventListener('shown.bs.dropdown', event => {
		const menu = event.target.closest('.filter-panel')?.querySelector('.filter-panel-menu');
		if (menu) {
			// from the button: the menu may not be in its place yet
			const below = window.innerHeight - event.target.getBoundingClientRect().bottom - 16;
			menu.style.maxHeight = Math.max(240, Math.min(608, below)) + 'px';
		}
	});
}
