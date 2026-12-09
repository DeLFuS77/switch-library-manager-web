// The forms of the preferences: saving them, and their save buttons.
// One of the files joined into resources/static/web.js by scripts/build-js.mjs, in the order of their names.

// The save buttons of the preferences (Settings, Organize, My account) are on only when something
// changed since the page was opened or last saved: the bar of Settings slides away, the other
// buttons go dim. A field filled by the app itself is noticed too: the form is looked at again
// after every input, change and click in it, and when code tells it so (slm:recheck).
function formState(form) {
	const values = [];
	for (const field of form.elements) {
		if (!field.name || field.disabled || field.type === 'submit' || field.type === 'button' || field.type === 'file') {
			continue;
		}
		values.push(field.name + '=' + ((field.type === 'checkbox' || field.type === 'radio') ? field.checked : field.value));
	}
	return JSON.stringify(values);
}

// Settings > Library and the wizard: the prod.keys (and title.keys) of the console are sent to the
// server of the app, which checks them and keeps them in its data folder; saved() is told where.
// A title.keys goes alone when a prod.keys is in use (data-keys-loaded).
function setupKeysUpload(box, saved) {
	if (!box || box.dataset.keysReady) {
		return;
	}
	box.dataset.keysReady = 'true';
	const chosen = box.querySelector('[data-keys-chosen]');
	const send = box.querySelector('[data-keys-send]');
	const inputs = [...box.querySelectorAll('[data-keys-file]')];
	const input = name => box.querySelector(`[data-keys-file="${name}"]`);
	const update = () => {
		chosen.textContent = inputs.filter(file => file.files.length).map(file => file.files[0].name).join(' · ');
		send.hidden = !input('prod_keys').files.length && !('keysLoaded' in box.dataset && input('title_keys').files.length);
	};
	box.querySelectorAll('[data-keys-pick]').forEach(button => {
		button.addEventListener('click', () => input(button.dataset.keysPick).click());
	});
	inputs.forEach(file => file.addEventListener('change', update));
	send.addEventListener('click', () => {
		const data = new FormData();
		inputs.filter(file => file.files.length).forEach(file => data.append(file.dataset.keysFile, file.files[0]));
		setButtonBusy(send, true);
		apiFetch('/settings/keys', { method: 'POST', body: data })
			.then(response => readJSON(response).then(json => ({ ok: response.ok, status: response.status, json })))
			.then(({ ok, status, json }) => {
				setButtonBusy(send, false);
				if (!ok) {
					// the server answered: an answer without a message (a proxy's) says its status
					const error = json.globalError || {};
					showFailure(error.strongMessage || t('Could not send the keys'), error.message || t('Unexpected server response (%v).', status));
					return;
				}
				showToast('alert-success', 'bi-check-circle-fill', json.strongMessage, json.message);
				if (json.folder) {
					box.dataset.keysLoaded = '';
				}
				inputs.forEach(file => {
					file.value = '';
				});
				update();
				saved(json);
			})
			.catch(() => {
				setButtonBusy(send, false);
				showFailure(t('Could not send the keys'), t('Could not reach the server.'), () => send.click());
			});
	});
}

// on the Settings page the new state of the keys shows after a reload
function initKeysUpload() {
	setupKeysUpload(document.querySelector('#settingsForm [data-keys-upload]'), () => setTimeout(() => window.location.reload(), 1500));
	// the title keys of the tickets of the games of the library, into title.keys
	const collect = document.querySelector('[data-title-keys-collect]');
	if (collect) {
		collect.addEventListener('click', () => {
			setButtonBusy(collect, true);
			apiFetch('/settings/title-keys/collect', { method: 'POST' })
				.then(response => readJSON(response).then(json => ({ ok: response.ok, status: response.status, json })))
				.then(({ ok, status, json }) => {
					setButtonBusy(collect, false);
					if (!ok) {
						const error = json.globalError || {};
						showFailure(error.strongMessage || t('Could not collect the title keys'), error.message || t('Unexpected server response (%v).', status), () => collect.click());
						return;
					}
					showToast('alert-success', 'bi-check-circle-fill', json.strongMessage, json.message);
					if (json.added > 0) {
						setTimeout(() => window.location.reload(), 1500);
					}
				})
				.catch(() => {
					setButtonBusy(collect, false);
					showFailure(t('Could not collect the title keys'), t('Could not reach the server.'), () => collect.click());
				});
		});
	}
}

function initSaveWhenChanged() {
	document.querySelectorAll('form[data-save-when-changed]').forEach(form => {
		let saved = formState(form);
		const buttons = [...form.querySelectorAll('button[type="submit"]')];
		const bar = form.querySelector('.save-bar');
		const update = () => {
			const changed = formState(form) !== saved;
			form.classList.toggle('is-unchanged', !changed);
			if (bar) {
				bar.classList.toggle('is-unchanged', !changed);
				bar.inert = !changed;
			} else {
				buttons.forEach(button => {
					button.disabled = !changed;
				});
			}
		};
		form.addEventListener('input', update);
		form.addEventListener('change', update);
		form.addEventListener('slm:recheck', update);
		// a control of the app that fills a field when clicked (a choice of colors, a picker)
		form.addEventListener('click', () => requestAnimationFrame(update));
		form.addEventListener('slm:saved', () => {
			saved = formState(form);
			update();
		});
		update();
	});
}

function onSubmit(form) {
	// only the messages of an earlier save, never a note that belongs to a field
	form.querySelectorAll(':scope > .alert[role="alert"]').forEach(alert => alert.remove());

	form.querySelectorAll('.is-invalid').forEach(e => e.classList.remove('is-invalid'));
	form.querySelectorAll('.invalid-feedback').forEach(e => e.parentNode.removeChild(e));

	const submitButton = form.querySelector('[type="submit"]');
	setButtonBusy(submitButton, true);

	const data = new FormData(form);
	apiFetch(form.action || window.location.href, {
		method: 'POST',
		body: new URLSearchParams(data).toString(),
		headers: {
			'Content-type': 'application/x-www-form-urlencoded'
		}
	}).then(response => {
		if (!response.ok) {
			throw response;
		}

		return response.json().then(jsonResponse => {
			insertAlert(form, 'alert-success', 'bi-check-circle-fill', jsonResponse.strongMessage, jsonResponse.message);
			// what is saved is the new starting point: the save button goes off until the next change
			form.dispatchEvent(new CustomEvent('slm:saved'));
			if (form.dataset.rescan) {
				// saving the settings rescans the library
				showSyncAlert();
				watchSync();
			}
		});
	}).catch(error => {
		if (!(error instanceof Response)) {
			// saving the same values again is safe
			showFailure(t('Could not save the changes'), t('Could not reach the server.'), () => onSubmit(form));
			return;
		}

		error.json().then(jsonResponse => {
			const globalError = jsonResponse.globalError || {};
			if (globalError.strongMessage || globalError.message) {
				insertAlert(form, 'alert-danger', 'bi-exclamation-triangle-fill', globalError.strongMessage || t('Could not save the changes'), globalError.message);
			} else if (jsonResponse.fieldErrors && jsonResponse.fieldErrors.length) {
				jsonResponse.fieldErrors.forEach(fieldError => {
					const field = form.querySelector(`[name="${CSS.escape(fieldError.field)}"]`);
					// a field the page does not have: the message is still shown
					if (!field) {
						showFailure(t('Could not save the changes'), fieldError.message);
						return;
					}
					const validationFeedback = document.createElement('div');
					validationFeedback.id = `validation-feedback-${fieldError.field}`;
					validationFeedback.classList.add('invalid-feedback');
					validationFeedback.appendChild(document.createTextNode(fieldError.message));

					field.setAttribute('aria-describedby', `validation-feedback-${fieldError.field}`);
					field.classList.add('is-invalid');
					// a field in a row that opens (a notification channel) opens it
					const row = field.closest('details');
					if (row) {
						row.open = true;
					}

					field.parentElement.appendChild(validationFeedback);
				});
				// the first field with an error is shown, also in another section of Settings
				const first = form.querySelector('.is-invalid');
				if (first) {
					document.dispatchEvent(new CustomEvent('slm:show-field', { detail: first }));
				}
			}
		}).catch(() => {
			showFailure(t('Could not save the changes'), t('Unexpected server response (%v).', error.status), () => onSubmit(form));
		});
	}).finally(() => {
		if (submitButton) {
			setButtonBusy(submitButton, false);
			form.dispatchEvent(new CustomEvent('slm:recheck'));
		}
	});
}

const OPERATION_LABELS = {
	mkdir: t('Create folder'),
	move: t('Move'),
	delete: t('Delete'),
	skip: t('Skip'),
	aside: t('Set aside'),
	cleanup: t('Clean up')
};

// apiFetch is fetch for the requests of the pages. When the session has ended (401) the page
// is opened again, which goes through the login and comes back to it; the promise then never
// settles, so nothing says the server could not be reached.
function apiFetch(url, options) {
	return fetch(url, options).then(response => {
		if (response.status === 401) {
			window.location.reload();
			return new Promise(() => {});
		}
		return response;
	});
}

// readJSON reads the JSON of an answer, or {} when it has none (the error page of a proxy)
function readJSON(response) {
	return response.json().catch(() => ({}));
}

function postForm(url, params) {
	return apiFetch(url, {
		method: 'POST',
		body: new URLSearchParams(params).toString(),
		headers: {
			'Content-type': 'application/x-www-form-urlencoded'
		}
	}).then(response => readJSON(response).then(json => {
		if (!response.ok) {
			const message = (json.globalError && json.globalError.message) || t('Unexpected server response (%v).', response.status);
			throw new Error(message);
		}
		return json;
	}));
}

// the kinds of changes of the preview, in the order of the summary: what needs a look first
const OPERATION_KINDS = [
	{ key: 'error', label: t('Error'), icon: 'bi-x-octagon' },
	{ key: 'review', label: t('Review'), icon: 'bi-exclamation-triangle' },
	{ key: 'aside', label: t('Set aside'), icon: 'bi-shield-exclamation' },
	{ key: 'move', label: t('Move'), icon: 'bi-arrow-right-circle' },
	{ key: 'rename', label: t('Rename'), icon: 'bi-input-cursor-text' },
	{ key: 'mkdir', label: t('Create folder'), icon: 'bi-folder-plus' },
	{ key: 'delete', label: t('Delete'), icon: 'bi-trash3' },
	{ key: 'skip', label: t('Skip'), icon: 'bi-skip-forward-circle' },
	{ key: 'cleanup', label: t('Empty folders'), icon: 'bi-folder-x' }
];

const splitPath = path => {
	const index = Math.max(path.lastIndexOf('/'), path.lastIndexOf('\\'));
	return index < 0 ? ['', path] : [path.slice(0, index), path.slice(index + 1)];
};
const nameId = name => (name.match(/\[([0-9A-Fa-f]{16})\]/) || [])[1];
const nameVersion = name => (name.match(/\[v(\d+)\]/) || [])[1];

