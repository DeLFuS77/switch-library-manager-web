// The page Consoles: Bring up to date (the files the library has newer go to the console, which
// asks before installing them), Remove from console (asked in a dialog; the console asks too, and
// copies the saves of the game to the library first), and the page asked again while the library
// is still counting what it has newer. And in Diagnostics, Delete of the reports of the consoles.
// Check all games (the console checks every game installed on it and tells the damaged ones, which
// Repair the damaged ones asks it to repair from the library) and Pass to another console.
// One of the files joined into resources/static/web.js by scripts/build-js.mjs, in the order of their names.

function consoleUpdateMessage(json) {
	if (!json.queued) {
		return t('Nothing to send: the console has everything your library has.');
	}
	const parts = [json.queued === 1 ? t('Sent 1 file: the console asks before installing.') : t('Sent %v files: the console asks before installing.', json.queued)];
	if (json.preparing) {
		parts.push(t('What is compressed first goes once it is ready (see Tasks).'));
	}
	if (json.left) {
		parts.push(t('%v files are left: bring it up to date again once these are installed.', json.left));
	}
	return parts.join(' ');
}

function initConsoleUpdate() {
	document.querySelectorAll('[data-console-update]').forEach(button => {
		button.addEventListener('click', () => {
			setButtonBusy(button, true);
			const compressed = netSendModeRemembered() === 'compressed';
			apiFetch('/api/install/consoles/' + encodeURIComponent(button.dataset.consoleUpdate) + '/update', {
				method: 'POST',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({ compressed }),
			})
				.then(response => readJSON(response).then(json => {
					if (!response.ok) {
						throw new Error(netErrorMessage(response, json));
					}
					showToast('alert-success', 'bi-check-circle-fill', '', consoleUpdateMessage(json));
					const icon = document.createElement('span');
					icon.className = 'bi bi-check2 me-2';
					icon.setAttribute('aria-hidden', 'true');
					setButtonBusy(button, false);
					button.disabled = true;
					button.replaceChildren(icon, document.createTextNode(t('Sent')));
				}))
				.catch(e => {
					setButtonBusy(button, false);
					showFailure(t('Could not send the update to the console'), e.message);
				});
		});
	});
}

function initConsoleRemove() {
	const modalElement = document.getElementById('consoleRemove');
	const list = document.querySelector('[data-console-list]');
	if (!modalElement || !list) {
		return;
	}
	const form = modalElement.querySelector('[data-console-remove-form]');
	const what = form.querySelector('[data-console-remove-what]');
	const error = form.querySelector('[data-console-remove-error]');
	const go = form.querySelector('[data-console-remove-go]');
	let row = null;

	list.addEventListener('click', e => {
		const button = e.target.closest('[data-console-remove]');
		if (!button || button.disabled) {
			return;
		}
		row = button.closest('[data-console-game]');
		what.textContent = what.dataset.text.replace('%v', row.dataset.consoleGameName).replace('%v', list.dataset.consoleName);
		error.hidden = true;
		go.disabled = false;
		Modal.getOrCreateInstance(modalElement).show();
	});

	form.addEventListener('submit', e => {
		e.preventDefault();
		if (!row) {
			return;
		}
		setButtonBusy(go, true);
		apiFetch('/api/install/consoles/' + encodeURIComponent(list.dataset.consoleList) + '/remove', {
			method: 'POST',
			headers: { 'Content-Type': 'application/json' },
			body: JSON.stringify({ titleId: row.dataset.consoleGame }),
		})
			.then(response => readJSON(response).then(json => {
				if (!response.ok) {
					throw new Error(netErrorMessage(response, json));
				}
				setButtonBusy(go, false);
				Modal.getOrCreateInstance(modalElement).hide();
				showToast('alert-success', 'bi-check-circle-fill', '', t('Asked: the console asks before removing it.'));
				// asked: the row says so until the console answers
				row.classList.add('is-removing');
				row.querySelector('[data-console-remove]').disabled = true;
				if (!row.querySelector('[data-console-asked]')) {
					const chip = document.createElement('span');
					chip.className = 'chip chip-console';
					chip.dataset.consoleAsked = '';
					const icon = document.createElement('span');
					icon.className = 'bi bi-hourglass-split';
					icon.setAttribute('aria-hidden', 'true');
					chip.append(icon, document.createTextNode(t('Asked to remove')));
					row.querySelector('.console-row-name').append(' ', chip);
				}
			}))
			.catch(e => {
				error.textContent = e.message || t('Could not reach the server.');
				error.hidden = false;
				setButtonBusy(go, false);
			});
	});
}

// Check all games and Repair the damaged ones: the console asks first, and the page shows how far
// it is once it answers (the page asks again in a moment while it checks)
function initConsoleVerify() {
	const ask = (button, action, done) => {
		setButtonBusy(button, true);
		apiFetch('/api/install/consoles/' + encodeURIComponent(button.dataset[action === 'verify' ? 'consoleVerify' : 'consoleRepair']) + '/' + action, { method: 'POST' })
			.then(response => readJSON(response).then(json => {
				if (!response.ok) {
					throw new Error(netErrorMessage(response, json));
				}
				showToast('alert-success', 'bi-check-circle-fill', '', done);
				setTimeout(() => window.location.reload(), 1500);
			}))
			.catch(e => {
				setButtonBusy(button, false);
				showFailure(action === 'verify' ? t('Could not ask the console to check its games') : t('Could not ask the console to repair its games'), e.message, () => ask(button, action, done));
			});
	};
	document.querySelectorAll('[data-console-verify]').forEach(button => {
		button.addEventListener('click', () => ask(button, 'verify', t('Asked: the console asks before checking its games.')));
	});
	// Cancel takes the question back or stops the check, also one of an NXDock that is closed
	const stop = button => {
		setButtonBusy(button, true);
		apiFetch('/api/install/consoles/' + encodeURIComponent(button.dataset.consoleVerifyStop) + '/verify/stop', { method: 'POST' })
			.then(response => readJSON(response).then(json => {
				if (!response.ok) {
					throw new Error(netErrorMessage(response, json));
				}
				window.location.reload();
			}))
			.catch(e => {
				setButtonBusy(button, false);
				showFailure(t('Could not cancel'), e.message, () => stop(button));
			});
	};
	document.querySelectorAll('[data-console-verify-stop]').forEach(button => {
		button.addEventListener('click', () => stop(button));
	});
	document.querySelectorAll('[data-console-repair]').forEach(button => {
		button.addEventListener('click', () => ask(button, 'repair', t('Asked: the console asks before repairing each game.')));
	});
}

// Pass to another console: the console chosen gets ready as the one of the card
function initConsolePrepare() {
	const modalElement = document.getElementById('consolePrepare');
	if (!modalElement) {
		return;
	}
	const form = modalElement.querySelector('[data-console-prepare-form]');
	const what = form.querySelector('[data-console-prepare-what]');
	const select = form.querySelector('[data-console-prepare-to]');
	const error = form.querySelector('[data-console-prepare-error]');
	const go = form.querySelector('[data-console-prepare-go]');
	let from = '';
	document.querySelectorAll('[data-console-prepare]').forEach(button => {
		button.addEventListener('click', () => {
			from = button.dataset.consolePrepare;
			what.textContent = what.dataset.text.replace('%v', button.dataset.consolePrepareName);
			// every console but the one of the card
			let first = null;
			[...select.options].forEach(option => {
				option.hidden = option.disabled = option.value === from;
				if (!option.disabled && !first) {
					first = option;
				}
			});
			select.value = first ? first.value : '';
			error.hidden = true;
			go.disabled = false;
			Modal.getOrCreateInstance(modalElement).show();
		});
	});
	form.addEventListener('submit', e => {
		e.preventDefault();
		if (!from || !select.value) {
			return;
		}
		setButtonBusy(go, true);
		apiFetch('/api/install/consoles/' + encodeURIComponent(from) + '/prepare', {
			method: 'POST',
			headers: { 'Content-Type': 'application/json' },
			body: JSON.stringify({ to: select.value }),
		})
			.then(response => readJSON(response).then(json => {
				if (!response.ok) {
					throw new Error(netErrorMessage(response, json));
				}
				setButtonBusy(go, false);
				Modal.getOrCreateInstance(modalElement).hide();
				showToast('alert-success', 'bi-check-circle-fill', '', t('Sent: open NXDock on %v to get it ready.', json.console));
			}))
			.catch(e => {
				error.textContent = e.message || t('Could not reach the server.');
				error.hidden = false;
				setButtonBusy(go, false);
			});
	});
}

// Diagnostics › Reports from the consoles: Delete, asked first; with the last one gone, the note
// that there are none
function initConsoleReports() {
	const section = document.querySelector('[data-console-reports]');
	if (!section) {
		return;
	}
	section.addEventListener('click', async e => {
		const button = e.target.closest('[data-console-report-delete]');
		if (!button || !await confirmDialog({ title: button.dataset.confirm, danger: true, confirmLabel: t('Delete') })) {
			return;
		}
		setButtonBusy(button, true);
		apiFetch(button.dataset.consoleReportDelete, { method: 'DELETE' })
			.then(response => readJSON(response).then(json => {
				if (!response.ok && response.status !== 404) {
					throw new Error(netErrorMessage(response, json));
				}
				button.closest('[data-console-report]').remove();
				if (!section.querySelector('[data-console-report]')) {
					section.querySelector('.net-saves').remove();
					section.querySelector('[data-console-reports-empty]').hidden = false;
				}
			}))
			.catch(error => {
				setButtonBusy(button, false);
				showFailure(t('Could not delete the report'), error.message);
			});
	});
}

// while the library counts what it has newer, the page asks again in a moment
function initConsolesCounting() {
	if (!document.querySelector('[data-consoles-counting]')) {
		return;
	}
	const again = () => {
		if (document.hidden || document.querySelector('.modal.show')) {
			setTimeout(again, 5000);
			return;
		}
		window.location.reload();
	};
	setTimeout(again, 5000);
}

document.addEventListener('DOMContentLoaded', () => {
	initConsoleUpdate();
	initConsoleRemove();
	initConsolesCounting();
	initConsoleReports();
	initConsoleVerify();
	initConsolePrepare();
});
