// Translations, notifications and alerts, shared by every page.
// The files of this folder are joined into resources/static/web.js by scripts/build-js.mjs, in the
// order of their names, and share one scope.

// the translations of the page, as JSON data (inline scripts are not allowed)
function readTranslations() {
	try {
		const data = document.getElementById('slm-translations');
		return data ? JSON.parse(data.textContent) : {};
	} catch (e) {
		return {};
	}
}

// Bundled with Bootstrap by esbuild into resources/static/web.js (npm run build).
// Importing Bootstrap also enables its data attributes (offcanvas, dismissible alerts, ...).
import { Dropdown, Modal, Tab, Tooltip } from 'bootstrap';
import qrcode from 'qrcode-generator';

// Translations of the texts below are provided by the server in the page language.
// "%v" placeholders are replaced by the arguments in order.
function t(text, ...args) {
	const translations = window.SLM_TRANSLATIONS || readTranslations();
	let result = translations[text] || text;
	args.forEach(arg => {
		result = result.replace('%v', arg);
	});
	return result;
}

// Messages appear as notifications in a corner of the screen and go away by themselves:
// successes after a few seconds, errors after a little longer. Hovering keeps them, and the
// same message is shown once.
const TOAST_SUCCESS_MS = 5000;
const TOAST_ERROR_MS = 10000;
const MAX_TOASTS = 4;

function toastStack() {
	let stack = document.getElementById('toastStack');
	if (!stack) {
		stack = document.createElement('div');
		stack.id = 'toastStack';
		stack.className = 'toast-stack';
		stack.setAttribute('aria-live', 'polite');
		document.body.appendChild(stack);
	}
	return stack;
}

// A notification leaves sliding to the right, and the ones under it close up from where they
// were; with less motion it only fades.
function closeToast(toast) {
	clearTimeout(toast.toastTimer);
	if (toast.isLeaving) {
		return;
	}
	toast.isLeaving = true;
	if (reducedMotion()) {
		toast.classList.remove('show');
		setTimeout(() => toast.remove(), 200);
		return;
	}
	toast.classList.add('is-leaving');
	setTimeout(() => removeToastSmoothly(toast), 230);
}

function removeToastSmoothly(toast) {
	const stack = toast.parentElement;
	if (!stack) {
		return;
	}
	const others = [...stack.children].filter(other => other !== toast);
	const before = new Map(others.map(other => [other, other.getBoundingClientRect().top]));
	toast.remove();
	others.forEach(other => {
		const shift = before.get(other) - other.getBoundingClientRect().top;
		if (shift) {
			other.animate([{ transform: `translateY(${shift}px)` }, { transform: 'none' }], { duration: 220, easing: 'cubic-bezier(.2, .8, .2, 1)' });
		}
	});
}

// the time left starts again, and so does its line
function startToastTimer(toast) {
	clearTimeout(toast.toastTimer);
	toast.toastTimer = setTimeout(() => closeToast(toast), toast.toastDuration);
	const line = toast.querySelector('.toast-timer');
	if (line) {
		line.style.animation = 'none';
		void line.offsetWidth;
		line.style.animation = '';
	}
}

// notifications that came while a dialog was open, such as the setup wizard, which they would
// cover: they are shown when it closes. Errors do not wait. They are made at once all the same,
// so the caller can still add to them (the reload of a finished synchronization).
const waitingToasts = [];
document.addEventListener('hidden.bs.modal', () => {
	if (!document.querySelector('.modal.show')) {
		waitingToasts.splice(0).forEach(placeToast);
	}
});

// a notice shown by the page opened next, when the one it is about is left
const NEXT_TOAST_KEY = 'slm_next_toast';
function toastOnNextPage(...notice) {
	sessionStorage.setItem(NEXT_TOAST_KEY, JSON.stringify({ notice, at: Date.now() }));
}

function showWaitingToast() {
	const waiting = JSON.parse(sessionStorage.getItem(NEXT_TOAST_KEY) || 'null');
	sessionStorage.removeItem(NEXT_TOAST_KEY);
	if (waiting && Date.now() - waiting.at < 15000) {
		showToast(...waiting.notice);
	}
}

// options.action adds a button to the toast ({ label, run }): pressing it closes the toast and
// runs it (Undo, Try again). A toast with an action is never merged with another one, as each
// action belongs to its own item.
function showToast(contextualClass, iconClass, strongMessage, message, options = {}) {
	const stack = toastStack();
	const key = contextualClass + '|' + strongMessage + '|' + message + (options.action ? '|' + Date.now() + Math.random() : '');
	const existing = [...stack.children, ...waitingToasts].find(toast => toast.dataset.toastKey === key && !toast.isLeaving);
	if (existing) {
		if (existing.isConnected) {
			startToastTimer(existing);
		}
		return existing;
	}

	const toast = document.createElement('div');
	toast.className = 'alert toast-note d-flex align-items-start gap-2 fade ' + contextualClass;
	toast.setAttribute('role', contextualClass === 'alert-danger' ? 'alert' : 'status');
	toast.dataset.toastKey = key;
	toast.toastDuration = contextualClass === 'alert-danger' ? TOAST_ERROR_MS : TOAST_SUCCESS_MS;
	toast.style.setProperty('--toast-ms', `${toast.toastDuration}ms`);

	// the tick of a success is drawn
	let icon;
	if (iconClass === 'bi-check-circle-fill') {
		icon = drawnTick();
		icon.classList.add('mt-1');
	} else {
		icon = document.createElement('span');
		icon.classList.add('bi', iconClass, 'flex-shrink-0', 'mt-1');
		icon.setAttribute('aria-hidden', 'true');
	}
	toast.appendChild(icon);

	const text = document.createElement('div');
	text.className = 'flex-grow-1';
	if (strongMessage) {
		const strong = document.createElement('strong');
		strong.textContent = strongMessage;
		text.appendChild(strong);
		text.appendChild(document.createTextNode(' '));
	}
	text.appendChild(document.createTextNode(message));
	toast.appendChild(text);

	if (options.action) {
		const action = document.createElement('button');
		action.type = 'button';
		action.className = 'btn btn-sm btn-link toast-action p-0 flex-shrink-0 align-self-center';
		action.textContent = options.action.label;
		action.addEventListener('click', () => {
			closeToast(toast);
			options.action.run();
		});
		toast.appendChild(action);
	}

	const close = document.createElement('button');
	close.type = 'button';
	close.className = 'btn-close flex-shrink-0';
	close.setAttribute('aria-label', t('Close'));
	close.addEventListener('click', () => closeToast(toast));
	toast.appendChild(close);

	const line = document.createElement('span');
	line.className = 'toast-timer';
	line.setAttribute('aria-hidden', 'true');
	toast.appendChild(line);

	toast.addEventListener('mouseenter', () => clearTimeout(toast.toastTimer));
	toast.addEventListener('mouseleave', () => startToastTimer(toast));
	toast.addEventListener('focusin', () => clearTimeout(toast.toastTimer));
	toast.addEventListener('focusout', () => startToastTimer(toast));

	if (contextualClass !== 'alert-danger' && document.querySelector('.modal.show')) {
		waitingToasts.push(toast);
	} else {
		placeToast(toast);
	}
	return toast;
}

function placeToast(toast) {
	const stack = toastStack();
	if (toast.classList.contains('alert-success')) {
		playSound('done');
	}
	stack.appendChild(toast);
	while (stack.children.length > MAX_TOASTS) {
		closeToast(stack.firstElementChild);
		stack.firstElementChild.remove();
	}
	// reading the layout first makes the fade-in run, also in a tab in the background
	void toast.offsetWidth;
	toast.classList.add('show');
	startToastTimer(toast);
}

// the messages the server put in the page (after saving a form) become notifications
function initFlashMessages() {
	document.querySelectorAll('[data-flash]').forEach(alert => {
		const danger = alert.classList.contains('alert-danger');
		showToast(danger ? 'alert-danger' : 'alert-success', danger ? 'bi-exclamation-triangle-fill' : 'bi-check-circle-fill', '', alert.textContent.trim());
		alert.remove();
	});
}

function insertAlert(element, contextualClass, iconClass, strongMessage, message, dismissible = true, id = "") {
	// alerts with an id stay in the page and are updated (the synchronization progress)
	if (id == "") {
		showToast(contextualClass, iconClass, strongMessage, message);
		return;
	}
	const alert = document.createElement('div');
	alert.classList.add('alert', contextualClass, 'd-flex', 'align-items-center', 'fade', 'show');
	if (dismissible) {
		alert.classList.add('alert-dismissible');
	}
	alert.setAttribute('role', 'alert');
	if (id != "") {
		alert.id = id;
	}

	const icon = document.createElement('span');
	icon.classList.add('bi', iconClass, 'flex-shrink-0', 'me-2');
	alert.appendChild(icon);

	const fullMessageWrapper = document.createElement('div');

	if (strongMessage) {
		const strongMessageWrapper = document.createElement('strong');
		strongMessageWrapper.appendChild(document.createTextNode(strongMessage));
		fullMessageWrapper.appendChild(strongMessageWrapper);
		fullMessageWrapper.appendChild(document.createTextNode(' '));
	}

	fullMessageWrapper.appendChild(document.createTextNode(message));
	alert.appendChild(fullMessageWrapper);

	if (dismissible) {
		const closeBtn = document.createElement('button');
		closeBtn.setAttribute('aria-label', t('Close'));
		closeBtn.setAttribute('type', 'button');
		closeBtn.classList.add('btn-close');
		closeBtn.dataset.bsDismiss = 'alert';
		alert.appendChild(closeBtn);
	}

	element.insertBefore(alert, element.firstChild);
	if (element.tagName === 'FORM') {
		// long forms: bring the feedback into view
		alert.scrollIntoView({ behavior: reducedMotion() ? 'auto' : 'smooth', block: 'center' });
	}
}

const SYNC_ALERT_ID = 'alert_sync';
const SYNC_POLL_INTERVAL = 1000;


// showFailure says what could not be done (the strong text, "Could not ignore the update"), with
// the message of the server; retry, when repeating the request is safe, adds "Try again".
function showFailure(what, message, retry) {
	return showToast('alert-danger', 'bi-exclamation-triangle-fill', what, message || t('Could not reach the server.'), retry ? { action: { label: t('Try again'), run: retry } } : {});
}

// setButtonBusy shows that a button is working: a spinner takes the place of its icon (or of the
// whole content when it has none), the button keeps its width and is off until it is done.
function setButtonBusy(button, busy) {
	if (!button) {
		return;
	}
	if (busy) {
		if (button.getAttribute('aria-busy') === 'true') {
			return;
		}
		button.dataset.busyWidth = button.style.width;
		button.style.width = button.getBoundingClientRect().width + 'px';
		const spinner = document.createElement('span');
		spinner.className = 'spinner-border spinner-border-sm btn-busy-spinner';
		spinner.setAttribute('aria-hidden', 'true');
		const icon = button.querySelector(':scope > .bi, :scope > span > .bi');
		if (icon) {
			icon.hidden = true;
			icon.dataset.busyIcon = 'true';
			icon.after(spinner);
			// the spinner keeps the space after the icon
			[...icon.classList].filter(name => /^m[es]-\d$/.test(name)).forEach(name => spinner.classList.add(name));
		} else {
			button.classList.add('is-busy-overlay');
			button.append(spinner);
		}
		button.setAttribute('aria-busy', 'true');
		button.disabled = true;
		return;
	}
	if (button.getAttribute('aria-busy') !== 'true') {
		button.disabled = false;
		return;
	}
	button.querySelectorAll('.btn-busy-spinner').forEach(spinner => spinner.remove());
	button.querySelectorAll('[data-busy-icon]').forEach(icon => {
		icon.hidden = false;
		delete icon.dataset.busyIcon;
	});
	button.classList.remove('is-busy-overlay');
	button.style.width = button.dataset.busyWidth || '';
	delete button.dataset.busyWidth;
	button.removeAttribute('aria-busy');
	button.disabled = false;
}

// confirmDialog asks before an action, in a window of the app instead of the one of the browser:
// a title, a line that explains it, and an optional list of what it touches (files and sizes),
// folded. It resolves true when the action is confirmed. Esc and the backdrop cancel; for an
// action that deletes (danger), the focus starts on the safe button.
//   list: texts, or { name, detail } (the size, the disk...)
//   warning: { title, items, text }, what must be read first, in sight: the files it names, and why
function confirmDialog({ title, body = '', list = [], warning = null, agree = '', danger = false, confirmLabel = '', icon = '' }) {
	return new Promise(resolve => {
		const element = document.createElement('div');
		element.className = 'modal fade confirm-dialog';
		element.tabIndex = -1;
		element.setAttribute('aria-modal', 'true');
		element.setAttribute('role', danger ? 'alertdialog' : 'dialog');
		const id = 'confirm' + Date.now();
		element.setAttribute('aria-labelledby', id + 'Title');
		const dialog = document.createElement('div');
		dialog.className = 'modal-dialog modal-dialog-centered';
		const content = document.createElement('div');
		content.className = 'modal-content';
		const main = document.createElement('div');
		main.className = 'modal-body d-flex gap-3';
		const mark = document.createElement('span');
		mark.className = 'confirm-dialog-icon bi flex-shrink-0 ' + (icon || (danger ? 'bi-exclamation-triangle' : 'bi-question-circle')) + (danger ? ' is-danger' : '');
		mark.setAttribute('aria-hidden', 'true');
		const text = document.createElement('div');
		text.className = 'flex-grow-1 min-w-0';
		const heading = document.createElement('h2');
		heading.className = 'h6 fw-semibold mb-1 confirm-dialog-title';
		heading.id = id + 'Title';
		heading.textContent = title;
		text.append(heading);
		if (body) {
			const line = document.createElement('p');
			line.className = 'small text-body-secondary mb-0';
			line.id = id + 'Body';
			line.textContent = body;
			element.setAttribute('aria-describedby', line.id);
			text.append(line);
		}
		if (list.length) {
			const fold = document.createElement('details');
			fold.className = 'confirm-dialog-list mt-2';
			const summary = document.createElement('summary');
			summary.className = 'small';
			summary.textContent = list.length === 1 ? t('Show the item') : t('Show the %v items', list.length);
			const items = document.createElement('ul');
			items.className = 'list-unstyled small mb-0';
			list.forEach(entry => {
				const item = document.createElement('li');
				const name = document.createElement('span');
				name.className = 'text-break';
				name.textContent = typeof entry === 'string' ? entry : entry.name;
				item.append(name);
				if (entry && entry.detail) {
					const detail = document.createElement('span');
					detail.className = 'text-body-secondary text-nowrap';
					detail.textContent = entry.detail;
					item.append(detail);
				}
				items.append(item);
			});
			fold.append(summary, items);
			text.append(fold);
		}
		[].concat(warning || []).forEach((warning, i) => {
			const box = document.createElement('div');
			box.className = 'confirm-dialog-warning mt-3';
			box.id = id + 'Warning' + i;
			const name = document.createElement('div');
			name.className = 'fw-semibold confirm-dialog-warning-title';
			const sign = document.createElement('span');
			sign.className = 'bi bi-exclamation-triangle me-1';
			sign.setAttribute('aria-hidden', 'true');
			name.append(sign, warning.title);
			const named = document.createElement('ul');
			named.className = 'list-unstyled mb-0';
			warning.items.forEach(entry => {
				const item = document.createElement('li');
				item.className = 'text-break';
				item.textContent = entry;
				named.append(item);
			});
			const why = document.createElement('div');
			why.className = 'text-body-secondary';
			why.textContent = warning.text;
			box.append(name, named, why);
			element.setAttribute('aria-describedby', [element.getAttribute('aria-describedby'), box.id].filter(Boolean).join(' '));
			text.append(box);
		});
		// what has to be ticked before it can go on
		const agreed = document.createElement('input');
		if (agree) {
			agreed.type = 'checkbox';
			agreed.className = 'form-check-input';
			agreed.id = id + 'Agree';
			const label = document.createElement('label');
			label.className = 'form-check-label';
			label.htmlFor = agreed.id;
			label.textContent = agree;
			const line = document.createElement('div');
			line.className = 'form-check mt-3 mb-0';
			line.append(agreed, label);
			text.append(line);
		}
		main.append(mark, text);
		const footer = document.createElement('div');
		footer.className = 'modal-footer';
		const cancel = document.createElement('button');
		cancel.type = 'button';
		cancel.className = 'btn btn-secondary rounded-pill';
		cancel.textContent = t('Cancel');
		cancel.dataset.bsDismiss = 'modal';
		const confirm = document.createElement('button');
		confirm.type = 'button';
		confirm.className = 'btn rounded-pill ' + (danger ? 'btn-danger' : 'btn-primary');
		confirm.textContent = confirmLabel || t('Continue');
		confirm.disabled = Boolean(agree);
		agreed.addEventListener('change', () => {
			confirm.disabled = !agreed.checked;
		});
		footer.append(cancel, confirm);
		content.append(main, footer);
		dialog.append(content);
		element.append(dialog);
		document.body.append(element);

		// a dialog asked from another one (Issues › Files that are not games) goes over it
		const over = document.querySelector('.modal.show');
		let answer = false;
		const modal = new Modal(element);
		confirm.addEventListener('click', () => {
			answer = true;
			modal.hide();
		});
		element.addEventListener('shown.bs.modal', () => (danger ? cancel : confirm).focus());
		element.addEventListener('hidden.bs.modal', () => {
			modal.dispose();
			element.remove();
			if (over && over.classList.contains('show')) {
				document.body.classList.add('modal-open');
				over.focus();
			}
			resolve(answer);
		});
		if (over) {
			element.classList.add('is-stacked');
		}
		modal.show();
		if (over) {
			const backdrops = document.querySelectorAll('.modal-backdrop');
			const backdrop = backdrops[backdrops.length - 1];
			if (backdrop) {
				backdrop.classList.add('is-stacked');
			}
		}
	});
}
