// Organize: the preview of the operations, ignoring and notification tests.
// One of the files joined into resources/static/web.js by scripts/build-js.mjs, in the order of their names.

// operationKind tells the kind of a change: a move within its folder renames, and a move
// that changes the title ID of the name needs a look
function operationKind(op) {
	if (op.error) {
		return 'error';
	}
	if (op.kind !== 'move' || !op.from || !op.to) {
		return op.kind;
	}
	const [fromFolder, fromName] = splitPath(op.from);
	const [toFolder, toName] = splitPath(op.to);
	const fromId = nameId(fromName);
	const toId = nameId(toName);
	if (fromId && toId && fromId.toUpperCase() !== toId.toUpperCase()) {
		return 'review';
	}
	return fromFolder === toFolder ? 'rename' : 'move';
}

// a file as its name, with its folder below
function pathCell(path, className) {
	const [folder, name] = splitPath(path || '');
	const cell = document.createElement('div');
	cell.className = `op-path ${className || ''}`;
	const strong = document.createElement('div');
	strong.className = 'op-name';
	strong.textContent = name;
	cell.append(strong);
	if (folder) {
		const small = document.createElement('div');
		small.className = 'op-folder';
		small.innerHTML = '<span class="bi bi-folder2 me-1" aria-hidden="true"></span>';
		small.append(folder);
		cell.append(small);
	}
	return cell;
}

// the groups of the list, in this order: what needs a look first, then the changes by kind
const OPERATION_GROUPS = ['error', 'review', 'aside', 'move', 'rename', 'mkdir', 'delete', 'cleanup'];
// the groups that can be left out of a run (#250): the folders are made with the moves that need
// them, and the problems and the files left as they are do nothing
const OPERATION_CHOOSABLE = ['review', 'aside', 'move', 'rename', 'delete', 'cleanup'];
// a change that counts in the button, as the server counts them
const operationCounts = op => !op.error && op.kind !== 'skip' && op.kind !== 'cleanup';
// the rows a group shows at once, and each time more are asked
const OPERATION_ROWS_AT_ONCE = 100;

// operationGroup tells the group of a change: a file left as it is, renamed in its folder
// instead of moved, or whose title ID changes needs a look
function operationGroup(op, key) {
	// the group the server tells, as a run that applies only some groups tells them apart (#250)
	if (key !== 'error' && op.group) {
		return op.group;
	}
	if (key === 'skip' || key === 'review' || ((key === 'move' || key === 'rename') && op.reason)) {
		return 'review';
	}
	return key;
}

// operationRow is a change of the list, with its kind
function operationRow(op, key, kinds) {
	const kind = kinds[key] || { key, label: OPERATION_LABELS[op.kind] || op.kind, icon: 'bi-dot' };
	const row = document.createElement('li');
	row.className = `op-row op-${key}`;
	row.dataset.opKind = key;

	const badge = document.createElement('span');
	badge.className = 'op-badge';
	badge.innerHTML = `<span class="bi ${kind.icon}" aria-hidden="true"></span>`;
	badge.append(kind.label);

	const body = document.createElement('div');
	body.className = 'op-body';
	if (op.kind === 'cleanup') {
		// the folders that are left empty, found when the changes are applied
		const note = document.createElement('div');
		note.className = 'op-name';
		note.textContent = op.reason || '';
		body.append(note);
	} else if (op.kind === 'mkdir') {
		body.append(pathCell(op.to || op.from));
	} else {
		body.append(pathCell(op.from || op.to));
	}
	if ((key === 'move' || key === 'rename' || key === 'review') && op.to) {
		const [fromFolder, fromName] = splitPath(op.from);
		const [toFolder, toName] = splitPath(op.to);
		const target = document.createElement('div');
		target.className = 'op-target';
		target.innerHTML = '<span class="bi bi-arrow-return-right" aria-hidden="true"></span>';
		const name = document.createElement('div');
		name.className = 'op-path';
		const strong = document.createElement('div');
		strong.className = 'op-name';
		strong.textContent = toName === fromName ? t('Same name') : toName;
		name.append(strong);
		if (toFolder !== fromFolder && toFolder) {
			const small = document.createElement('div');
			small.className = 'op-folder';
			small.innerHTML = '<span class="bi bi-folder2-open me-1" aria-hidden="true"></span>';
			small.append(toFolder);
			name.append(small);
		}
		target.append(name);
		body.append(target);
		// why a file is renamed in its folder instead of moved
		const notes = op.reason ? [op.reason] : [];
		if (key === 'review') {
			notes.push(t('The title ID of the name changes (%v → %v): the file holds several contents or had a wrong name. Check it before applying.', nameId(fromName), nameId(toName)));
		} else if (nameVersion(fromName) && nameVersion(toName) && nameVersion(fromName) !== nameVersion(toName)) {
			notes.push(t('The version of the name changes: v%v → v%v (the update the file holds).', nameVersion(fromName), nameVersion(toName)));
		}
		notes.forEach(text => {
			const note = document.createElement('div');
			note.className = 'op-note';
			note.textContent = text;
			body.append(note);
		});
	} else if (op.kind !== 'cleanup' && (op.error || op.reason)) {
		const note = document.createElement('div');
		note.className = 'op-note';
		note.textContent = op.error ? t('Error: %v', op.error) : op.reason;
		body.append(note);
	}

	row.append(badge, body);
	return row;
}

// renderOperations lists the changes in groups that open and close, closed at first, with their
// counts as the summary: only the problems are open, as they ask for something. The rows of a
// group are made when it is opened, a hundred at a time, so a list of thousands stays fast.
function renderOperations(result) {
	const list = document.getElementById('organizeOperations');
	list.replaceChildren();
	const kinds = Object.fromEntries(OPERATION_KINDS.map(kind => [kind.key, kind]));
	const heads = {
		error: { label: t('With problems'), icon: 'bi-x-octagon' },
		review: { label: t('Needs a look'), icon: 'bi-exclamation-triangle' }
	};
	const groups = {};
	result.operations.forEach(op => {
		const key = operationKind(op);
		const group = operationGroup(op, key);
		(groups[group] = groups[group] || []).push({ op, key });
	});

	const order = OPERATION_GROUPS.concat(Object.keys(groups).filter(key => !OPERATION_GROUPS.includes(key)));
	order.filter(key => groups[key]).forEach(key => {
		const entries = groups[key];
		const kind = heads[key] || kinds[key] || { label: key, icon: 'bi-dot' };
		const item = document.createElement('li');
		item.className = `op-group op-${key}`;
		const details = document.createElement('details');
		const head = document.createElement('summary');
		head.className = 'op-group-head';
		head.innerHTML = `<span class="bi ${kind.icon}" aria-hidden="true"></span>`;
		const label = document.createElement('span');
		label.className = 'op-group-label';
		label.textContent = kind.label;
		head.append(label);
		const count = document.createElement('span');
		count.className = 'op-chip-count';
		count.textContent = entries.length;
		const chevron = document.createElement('span');
		chevron.className = 'bi bi-chevron-down op-group-chevron';
		chevron.setAttribute('aria-hidden', 'true');
		head.append(count, chevron);
		if (OPERATION_CHOOSABLE.includes(key)) {
			// the group goes in the run while it is ticked; a click on it does not open the group
			const tick = document.createElement('input');
			tick.type = 'checkbox';
			tick.className = 'form-check-input op-group-tick';
			tick.checked = true;
			tick.dataset.organizeGroup = key;
			tick.dataset.organizeChanges = entries.filter(entry => operationCounts(entry.op)).length;
			tick.setAttribute('aria-label', t('Apply the changes of %v', kind.label));
			tick.addEventListener('change', () => list.dispatchEvent(new Event('organize-chosen')));
			head.prepend(tick);
		} else if (key === 'mkdir') {
			const note = document.createElement('span');
			note.className = 'op-group-note';
			note.textContent = t('made with the moves that need them');
			count.before(note);
		}

		const rows = document.createElement('ul');
		rows.className = 'op-list list-unstyled';
		const more = document.createElement('button');
		more.type = 'button';
		more.className = 'btn btn-sm btn-outline-secondary rounded-pill op-group-more';
		let shown = 0;
		const showMore = () => {
			entries.slice(shown, shown + OPERATION_ROWS_AT_ONCE).forEach(entry => rows.append(operationRow(entry.op, entry.key, kinds)));
			shown = Math.min(entries.length, shown + OPERATION_ROWS_AT_ONCE);
			more.textContent = t('Show %v more', Math.min(OPERATION_ROWS_AT_ONCE, entries.length - shown));
			more.hidden = shown >= entries.length;
		};
		more.hidden = true;
		more.addEventListener('click', showMore);
		details.addEventListener('toggle', () => {
			if (details.open && shown === 0) {
				showMore();
			}
		});
		details.append(head, rows, more);
		item.append(details);
		list.append(item);
		if (key === 'error') {
			showMore();
			details.open = true;
		}
	});
}

// organizeProgress shows in its box the task that moves the files while it runs: the file or game
// it is on and how many are done
function organizeProgress(box) {
	const bar = box.querySelector('[data-organize-bar]');
	const message = box.querySelector('[data-organize-message]');
	const count = box.querySelector('[data-organize-count]');
	let polling = null;
	const follow = () => fetch('/api/tasks', { cache: 'no-store', headers: { Accept: 'application/json' } })
		.then(response => (response.ok ? response.json() : []))
		.then(tasks => {
			const task = tasks.find(candidate => candidate.status === 'running' && (candidate.kind === 'organize' || candidate.kind === 'cleanup'));
			if (!task || task.total <= 0 || task.current < 0) {
				return;
			}
			// known how far it is: the bar of the total instead of the blue of work
			bar.classList.remove('is-work');
			const percent = Math.min(100, Math.round(task.current * 100 / task.total));
			bar.classList.remove('w-100');
			bar.style.width = `${percent}%`;
			bar.style.setProperty('--pct', percent);
			message.textContent = taskText(task);
			count.textContent = `${task.current} / ${task.total} \u00b7 ${percent}%`;
		})
		.catch(() => {});
	return {
		start() {
			// not known yet how much is left: the blue of work
			bar.classList.add('progress-bar-striped', 'progress-bar-animated', 'w-100', 'is-work');
			bar.style.width = '';
			message.textContent = '';
			count.textContent = '';
			box.hidden = false;
			box.scrollIntoView({ behavior: reducedMotion() ? 'auto' : 'smooth', block: 'start' });
			// asked again once answered, so an answer that comes late cannot move the bar back
			const token = {};
			polling = token;
			const ask = () => follow().then(() => {
				if (polling === token) {
					token.timer = setTimeout(ask, 700);
				}
			});
			token.timer = setTimeout(ask, 700);
		},
		stop() {
			if (polling) {
				clearTimeout(polling.timer);
			}
			polling = null;
			box.hidden = true;
		}
	};
}

// what was done in the inbox, told once more when a quick scan draws the page again before it can
// be read
const INBOX_DONE_KEY = 'slm-inbox-done';
function rememberInbox(done) {
	sessionStorage.setItem(INBOX_DONE_KEY, JSON.stringify({ ...done, at: Date.now() }));
}

// tellDeleted says how many files of the inbox were deleted
function tellDeleted({ deleted, failed, freed }) {
	if (failed) {
		showToast('alert-warning', 'bi-exclamation-triangle-fill', t('%v files could not be deleted', failed), t('Tasks tells why.'));
	} else {
		showToast('alert-success', 'bi-check-circle-fill', t('Deleted'), deleted === 1 ? t('1 file deleted, %v freed', formatSize(freed)) : t('%v files deleted, %v freed', deleted, formatSize(freed)));
	}
}

// tellMoved says how many files left the inbox, and why others stay
function tellMoved({ moved, failed }) {
	const text = moved ? (moved === 1 ? t('1 file moved to the library.') : t('%v files moved to the library.', moved)) : '';
	if (failed?.length) {
		notificationResults(showToast('alert-warning', 'bi-exclamation-triangle-fill', t('Some files stay in the inbox'), text), failed);
	} else {
		showToast('alert-success', 'bi-check-circle-fill', t('Done!'), text);
	}
}

// The inbox: its folder, and the files of it chosen to go to the library (#266)
function initInbox() {
	const panel = document.querySelector('[data-inbox]');
	if (!panel) {
		return;
	}
	const last = JSON.parse(sessionStorage.getItem(INBOX_DONE_KEY) || 'null');
	sessionStorage.removeItem(INBOX_DONE_KEY);
	if (last && Date.now() - last.at < 10000) {
		('deleted' in last ? tellDeleted : tellMoved)(last);
	}
	const field = panel.querySelector('#inbox_folder');
	const folderForm = panel.querySelector('[data-inbox-folder-form]');
	// only its loose files, as at the top of a drive: always so with the library inside it
	const flat = panel.querySelector('#inbox_flat');
	const library = flat.dataset.library.split('\n').filter(Boolean);
	const folderKey = path => path.trim().replace(/[\\/]+/g, '/').replace(/\/$/, '').toLowerCase();
	let chosenFlat = flat.checked;
	const lockFlat = () => {
		const inbox = field.value.trim();
		const around = inbox !== '' && library.some(folder => folderKey(folder).startsWith(`${folderKey(inbox)}/`));
		if (around && !flat.disabled) {
			chosenFlat = flat.checked;
		}
		flat.checked = around || (flat.disabled ? chosenFlat : flat.checked);
		flat.disabled = around;
	};
	field.addEventListener('input', lockFlat);
	lockFlat();
	folderBrowser(panel.querySelector('#inboxBrowser'), panel.querySelector('[data-inbox-browse]'), () => field.value.trim(), path => {
		field.value = path;
		lockFlat();
	});
	// where in the library its games go; the browser opens there, or in the library
	const target = panel.querySelector('#inbox_target');
	folderBrowser(panel.querySelector('#inboxTargetBrowser'), panel.querySelector('[data-inbox-target-browse]'), () => target.value.trim() || target.placeholder, path => {
		target.value = path;
	});
	const rename = panel.querySelector('#inbox_rename');
	const gameFolders = panel.querySelector('#inbox_game_folders');
	const change = panel.querySelector('[data-inbox-change]');
	change?.addEventListener('click', event => {
		folderForm.hidden = !folderForm.hidden;
		change.setAttribute('aria-expanded', String(!folderForm.hidden));
		// with the keyboard alone: the help that opens with the field would cover the ones below it
		if (!folderForm.hidden && event.detail === 0) {
			field.focus();
		}
	});
	const saveFolder = (folder, button) => {
		setButtonBusy(button, true);
		postForm('/organize/inbox/folder', {
			folder,
			target: target.value.trim(),
			flat: String(flat.checked && !flat.disabled),
			rename: String(rename.checked),
			game_folders: String(gameFolders.checked)
		}).then(() => {
			// drawn again with it: the scan it starts shows on the page
			field.defaultValue = field.value;
			target.defaultValue = target.value;
			[flat, rename, gameFolders].forEach(box => {
				box.defaultChecked = box.checked;
			});
			history.replaceState(history.state, '', '#inbox');
			window.location.reload();
		}).catch(error => {
			setButtonBusy(button, false);
			showFailure(t('Could not save the folder'), error.message);
		});
	};
	const save = panel.querySelector('[data-inbox-save]');
	const saveWritten = () => {
		if (field.value.trim()) {
			saveFolder(field.value.trim(), save);
		} else {
			field.focus();
		}
	};
	save.addEventListener('click', saveWritten);
	[field, target].forEach(input => input.addEventListener('keydown', e => {
		if (e.key === 'Enter') {
			e.preventDefault();
			saveWritten();
		}
	}));
	const off = panel.querySelector('[data-inbox-off]');
	off?.addEventListener('click', async () => {
		if (await confirmDialog({
			title: t('Stop using the inbox?'),
			body: t('Its files stay in the folder: only the library stops looking at them.'),
			confirmLabel: off.textContent.trim()
		})) {
			saveFolder('', off);
		}
	});
	const scan = panel.querySelector('[data-inbox-scan]');
	scan?.addEventListener('click', () => {
		setButtonBusy(scan, true);
		postForm('/organize/inbox/scan', {}).then(() => {
			showSyncAlert();
			watchSync();
		}).catch(error => showFailure(t('Synchronization could not be started.'), error.message))
			.finally(() => setButtonBusy(scan, false));
	});

	const list = panel.querySelector('[data-inbox-list]');
	if (!list) {
		return;
	}
	const all = list.querySelector('[data-inbox-all]');
	const files = [...list.querySelectorAll('[data-inbox-file]:not(:disabled)')];
	const move = list.querySelector('[data-inbox-move]');
	const text = list.querySelector('[data-inbox-move-text]');
	const nothing = text.textContent;
	const rows = list.querySelectorAll('[data-inbox-row]');
	slideRowsIn(rows);
	document.getElementById('tabInbox').addEventListener('click', () => slideRowsIn(rows));
	const chosen = () => files.filter(file => file.checked);
	// one that takes the place of a modified file is only chosen by itself, never with all of them
	const safe = files.filter(file => !file.dataset.replaces && !file.dataset.evicts);
	all.disabled = safe.length === 0;
	const update = () => {
		const count = chosen().length;
		all.checked = safe.length > 0 && safe.every(file => file.checked);
		all.indeterminate = count > 0 && !all.checked;
		move.disabled = count === 0;
		text.textContent = count === 0 ? nothing : (count === 1 ? t('Move 1 file to the library') : t('Move %v files to the library', count));
		// what is ticked is not a change to lose: the list is drawn again after each scan
		[all, ...files].forEach(box => {
			box.defaultChecked = box.checked;
		});
	};
	all.addEventListener('change', () => {
		(all.checked ? safe : files).forEach(file => {
			file.checked = all.checked;
		});
		update();
	});
	files.forEach(file => file.addEventListener('change', () => {
		update();
		text.classList.remove('is-bumping');
		void text.offsetWidth;
		text.classList.add('is-bumping');
	}));
	update();

	const progress = organizeProgress(panel.querySelector('[data-organize-progress]'));
	move.addEventListener('click', async () => {
		const picked = chosen();
		const taking = picked.filter(file => file.dataset.replaces);
		// the ones with the name of a modified file, which goes: for good without the quarantine
		const evicting = picked.filter(file => file.dataset.evicts);
		const forever = evicting.length > 0 && 'forGood' in list.dataset;
		const places = count => count === 1 ? t('1 takes the place of a modified file') : t('%v take the place of a modified file', count);
		if (!await confirmDialog({
			title: text.textContent,
			// to undo it brings back the original alone
			body: evicting.length > 0 ? t('They get the names and folders shown.') : t('They get the names and folders shown. No file is written over, and you can undo it from Actions.'),
			warning: [evicting.length > 0 && {
				title: places(evicting.length),
				items: evicting.map(file => file.dataset.evicts),
				text: forever ? t('What is modified is deleted for good.') : t('What is modified goes to the quarantine, where it can be put back.')
			}, taking.length > 0 && {
				title: places(taking.length),
				items: taking.flatMap(file => file.dataset.replaces.split('\n')),
				text: t('What is modified stays on the disk, as an old version: Space and the automatic cleanup may delete it.')
			}].filter(Boolean),
			agree: forever ? t('I know they cannot be recovered') : '',
			danger: forever,
			confirmLabel: t('Move')
		})) {
			return;
		}
		const params = new URLSearchParams();
		picked.forEach(file => params.append('path', file.value));
		// the ones told of: the server refuses any other that takes the place of a modified file
		taking.forEach(file => params.append('warned', file.value));
		evicting.forEach(file => params.append('replace', file.value));
		params.append('forever', forever);
		setButtonBusy(move, true);
		list.inert = true;
		progress.start();
		postForm('/organize/inbox/move', params).then(json => {
			// the ones that left go to the right, to the library
			if (!json.failed?.length) {
				picked.forEach((file, i) => {
					const row = file.closest('[data-inbox-row]');
					row.style.setProperty('--row-i', Math.min(i, 8));
					row.classList.add('is-leaving');
				});
			}
			tellMoved(json);
			rememberInbox(json);
			showSyncAlert();
			watchSync();
		}).catch(error => {
			showFailure(t('Could not move the files'), error.message);
			list.inert = false;
		}).finally(() => {
			progress.stop();
			setButtonBusy(move, false);
		});
	});
}

// The files that stay in the inbox, deleted from their window: all of them, or the one of a row. One
// with something to know first is never ticked by itself, and for good only once it is ticked too
function initInboxDelete() {
	const form = document.querySelector('[data-inbox-delete-form]');
	if (!form) {
		return;
	}
	const modal = form.closest('.modal');
	const submit = form.querySelector('[type="submit"]');
	const label = form.querySelector('[data-remove-label]');
	const rows = [...form.querySelectorAll('[data-inbox-leftover]')].map(row => ({ row, box: row.querySelector('input') }));
	const chosen = () => rows.filter(({ box }) => box.checked).map(({ box }) => box);
	const update = () => {
		const files = chosen();
		const size = files.reduce((sum, box) => sum + Number(box.dataset.size), 0);
		label.textContent = files.length === 0 ? t('Delete') : files.length === 1 ? t('Delete 1 file (%v)', formatSize(size)) : t('Delete %v files (%v)', files.length, formatSize(size));
		submit.disabled = files.length === 0 || (form.elements.forever && !form.elements.forever.checked);
	};
	// the window as it opens: every file, or only the one of path; what is ticked then is no change
	// to lose, and what is changed in it is one until it closes
	const show = path => {
		rows.forEach(({ row, box }) => {
			row.hidden = Boolean(path) && box.value !== path;
			box.checked = box.defaultChecked = !row.hidden && !('caution' in box.dataset);
		});
		if (form.elements.forever) {
			form.elements.forever.checked = false;
		}
		update();
	};
	document.querySelectorAll('[data-inbox-delete]').forEach(button => button.addEventListener('click', () => {
		show(button.dataset.inboxDelete);
		Modal.getOrCreateInstance(modal).show(button);
	}));
	modal.addEventListener('hidden.bs.modal', () => show(''));
	form.addEventListener('change', update);
	form.addEventListener('submit', e => {
		e.preventDefault();
		const files = chosen();
		const params = new URLSearchParams({ forever: Boolean(form.elements.forever?.checked) });
		files.forEach(box => params.append('path', box.value));
		// the ones told something of: the server refuses any other it has something to tell of
		files.filter(box => 'caution' in box.dataset).forEach(box => params.append('warned', box.value));
		setButtonBusy(submit, true);
		runAsTask(() => postForm('/organize/inbox/delete', params)).then(result => {
			setButtonBusy(submit, false);
			Modal.getOrCreateInstance(modal).hide();
			if (!result.failed) {
				const gone = new Set(files.map(box => box.value));
				document.querySelectorAll('.inbox-trash').forEach(button => {
					if (gone.has(button.dataset.inboxDelete)) {
						const row = button.closest('[data-inbox-row]');
						row.classList.add('is-gone');
						row.inert = true;
					}
				});
			}
			tellDeleted(result);
			rememberInbox(result);
			watchSync();
		}).catch(error => {
			setButtonBusy(submit, false);
			update();
			showFailure(t('Could not delete the files'), error.message);
		});
	});
}

function initOrganize() {
	// the modified files are set aside only with the damaged ones (#248)
	const asideFailed = document.getElementById('set_aside_failed');
	const asideModified = document.getElementById('set_aside_modified');
	if (asideFailed && asideModified) {
		asideFailed.addEventListener('change', () => {
			asideModified.disabled = !asideFailed.checked;
		});
	}
	// the colons stay only in names that are not for the Switch, which keep ASCII only (#254)
	const safeNames = document.getElementById('switch_safe_file_names');
	const keepColons = document.getElementById('keep_colons');
	if (safeNames && keepColons) {
		safeNames.addEventListener('change', () => {
			keepColons.disabled = safeNames.checked;
		});
	}
	const result = document.getElementById('organizeResult');
	if (!result) {
		return;
	}

	const title = document.getElementById('organizeResultTitle');
	const runButton = document.getElementById('organizeRun');
	const actionButtons = document.querySelectorAll('[data-organize-action]');
	let currentAction = null;

	// the button pressed shows that it works, the others wait
	const setBusy = (busy, pressed) => {
		actionButtons.forEach(button => button.disabled = busy);
		// nothing ticked, nothing to apply
		runButton.disabled = busy || chosenChanges() === 0;
		if (pressed) {
			setButtonBusy(pressed, busy);
		}
	};

	// the groups ticked in the preview (#250): null with every one ticked, as a run of the
	// automation, which applies them all
	const operationsList = document.getElementById('organizeOperations');
	let previewChanges = 0;
	const chosenGroups = () => {
		const ticks = [...operationsList.querySelectorAll('[data-organize-group]')];
		return ticks.every(tick => tick.checked) ? null : ticks.filter(tick => tick.checked).map(tick => tick.dataset.organizeGroup);
	};
	const chosenChanges = () => {
		let changes = previewChanges;
		operationsList.querySelectorAll('[data-organize-group]').forEach(tick => {
			if (!tick.checked) {
				changes -= Number(tick.dataset.organizeChanges);
			}
		});
		// no file moves: no folder is made
		const moving = [...operationsList.querySelectorAll('[data-organize-group]')]
			.some(tick => tick.checked && ['move', 'rename', 'review'].includes(tick.dataset.organizeGroup));
		const folders = operationsList.querySelector('.op-mkdir .op-chip-count');
		if (!moving && folders) {
			changes -= Number(folders.textContent);
		}
		return Math.max(0, changes);
	};
	const showChosen = () => {
		const changes = chosenChanges();
		runButton.textContent = changes === 1 ? t('Apply 1 change') : t('Apply %v changes', changes);
		runButton.disabled = changes === 0;
	};
	operationsList.addEventListener('organize-chosen', showChosen);

	const verifyNote = document.querySelector('[data-organize-verify]');
	const show = (response, action) => {
		result.classList.remove('d-none');
		renderOperations(response);
		if (verifyNote) {
			verifyNote.hidden = !response.needsVerify;
			verifyNote.classList.toggle('d-none', !response.needsVerify);
			const text = verifyNote.querySelector('[data-organize-verify-text]');
			text.textContent = text.dataset.text.replace('%v', response.needsVerify || 0);
		}

		if (response.dryRun) {
			title.textContent = response.changes === 0 ? t('Preview: nothing to change') : (response.changes === 1 ? t('Preview: 1 change') : t('Preview: %v changes', response.changes)) + (response.errors ? (response.errors === 1 ? t(', 1 problem') : t(', %v problems', response.errors)) : '');
			currentAction = action;
			previewChanges = response.changes;
			showChosen();
			runButton.classList.toggle('d-none', response.changes === 0);
		} else {
			title.textContent = (response.changes === 1 ? t('Done: 1 change') : t('Done: %v changes', response.changes)) + (response.errors ? t(', %v failed', response.errors) : '');
			runButton.classList.add('d-none');
			currentAction = null;
			showSyncAlert();
			watchSync();
			if (response.changes > 0 && !response.errors) {
				playSuccessMoment(result, title);
			}
		}
		result.scrollIntoView({ behavior: reducedMotion() ? 'auto' : 'smooth', block: 'start' });
	};

	const preview = button => {
		setBusy(true, button);
		postForm('/organize/preview', { action: button.dataset.organizeAction })
			.then(response => show(response, button.dataset.organizeAction))
			// a preview changes nothing: it can be asked again
			.catch(error => showFailure(t('Could not make the preview'), error.message, () => preview(button)))
			.finally(() => setBusy(false, button));
	};
	actionButtons.forEach(button => button.addEventListener('click', () => preview(button)));

	// while the changes are applied, the progress of the task
	const progress = organizeProgress(document.querySelector('#panelActions [data-organize-progress]'));
	const startProgress = () => {
		result.classList.add('d-none');
		progress.start();
	};
	const stopProgress = () => {
		progress.stop();
		result.classList.remove('d-none');
	};

	runButton.addEventListener('click', async () => {
		if (!currentAction) {
			return;
		}
		// what is applied: the changes of the groups ticked (#250)
		const total = chosenChanges();
		const list = [...operationsList.querySelectorAll('[data-organize-group]')].filter(tick => tick.checked).map(tick => {
			const head = tick.closest('.op-group-head');
			return { name: head.querySelector('.op-group-label').textContent, detail: tick.dataset.organizeChanges };
		}).filter(group => Number(group.detail) > 0);
		if (!await confirmDialog({
			title: t('Apply the changes shown in the preview? Files will be moved or deleted.'),
			body: total ? (total === 1 ? t('1 change') : t('%v changes', total)) : '',
			list,
			danger: true,
			confirmLabel: runButton.textContent
		})) {
			return;
		}
		setBusy(true, runButton);
		startProgress();
		const groups = chosenGroups();
		postForm('/organize/run', groups ? { action: currentAction, groups: groups.join(',') } : { action: currentAction })
			.then(response => {
				stopProgress();
				show(response, currentAction);
			})
			.catch(error => {
				stopProgress();
				showFailure(t('Could not apply the changes'), error.message);
			})
			.finally(() => setBusy(false, runButton));
	});
}

// the icons of the files of an undo, by how each one stands
const UNDO_STATE_ICONS = {
	back: 'bi-check-circle text-success-emphasis',
	done: 'bi-check-circle text-success-emphasis',
	gone: 'bi-dash-circle text-body-secondary',
	failed: 'bi-x-octagon text-danger-emphasis'
};

// undoFileRow is a file of an undo: where it is, and what happens to it
function undoFileRow(file) {
	const warned = !UNDO_STATE_ICONS[file.state];
	const row = document.createElement('li');
	const icon = document.createElement('span');
	icon.className = `bi ${UNDO_STATE_ICONS[file.state] || 'bi-exclamation-triangle text-warning-emphasis'}`;
	icon.setAttribute('aria-hidden', 'true');
	const paths = document.createElement('div');
	paths.className = 'paths';
	const path = document.createElement('div');
	path.textContent = file.path;
	path.title = file.path;
	const text = document.createElement('div');
	text.className = `from${warned ? ' text-warning-emphasis' : ''}${file.state === 'failed' ? ' text-danger-emphasis' : ''}`;
	text.textContent = file.text;
	paths.append(path, text);
	row.append(icon, paths);
	return row;
}

// Undo of an earlier organize: the window looks at each file first without changing anything,
// and puts back the ones that can go back once confirmed, as a task
function initUndoOrganize() {
	const element = document.getElementById('undoModal');
	if (!element) {
		return;
	}
	const modal = Modal.getOrCreateInstance(element);
	const part = name => element.querySelector(`[data-undo-${name}]`);
	const confirm = part('confirm');
	const cancel = part('cancel');
	let runId = null;
	let done = false;
	// d-none as well: a part laid out with d-flex shows whatever hidden says
	const showOnly = name => ['loading', 'check', 'running', 'done'].forEach(other => {
		part(other).hidden = other !== name;
		part(other).classList.toggle('d-none', other !== name);
	});

	document.querySelectorAll('[data-undo-run]').forEach(button => button.addEventListener('click', () => {
		runId = button.dataset.undoRun;
		done = false;
		part('title').textContent = button.closest('.undo-run').querySelector('.fw-semibold').textContent;
		confirm.disabled = true;
		confirm.hidden = false;
		cancel.disabled = false;
		part('button').textContent = '';
		showOnly('loading');
		modal.show();
		postForm('/organize/undo/check', { id: runId }).then(response => {
			part('title').textContent = response.title;
			part('back').textContent = response.backText;
			part('skipped').textContent = response.skippedText;
			part('gone').textContent = response.goneText;
			part('button').textContent = response.buttonText;
			part('files').replaceChildren(...response.files.map(undoFileRow));
			const more = part('more');
			more.hidden = !response.more;
			more.textContent = more.dataset.text.replace('%v', response.more);
			confirm.disabled = response.back === 0;
			showOnly('check');
		}).catch(error => {
			modal.hide();
			showFailure(t('Could not look at the files to put back'), error.message, () => button.click());
		});
	}));

	confirm.addEventListener('click', () => {
		if (!runId) {
			return;
		}
		setButtonBusy(confirm, true);
		cancel.disabled = true;
		showOnly('running');
		postForm('/organize/undo/run', { id: runId }).then(response => {
			done = true;
			part('message').textContent = response.message;
			part('left').replaceChildren(...response.skipped.map(undoFileRow));
			showOnly('done');
			confirm.hidden = true;
			cancel.textContent = t('Close');
			showSyncAlert();
			watchSync();
		}).catch(error => {
			modal.hide();
			showFailure(t('Could not put the files back'), error.message);
		}).finally(() => {
			setButtonBusy(confirm, false);
			cancel.disabled = false;
		});
	});

	// the list of the organizes kept changed: drawn again
	element.addEventListener('hidden.bs.modal', () => {
		if (done) {
			window.location.reload();
		}
	});
}

// shiftCount changes a counter of the page by delta: the count of the title, the badges of the
// menus; one that reaches 0 is hidden. "99+" is left as it is.
function shiftCount(elements, delta) {
	elements.forEach(element => {
		const text = element.firstChild && element.firstChild.nodeType === Node.TEXT_NODE ? element.firstChild : null;
		if (!text || text.textContent.includes('+')) {
			return;
		}
		const value = Number(text.textContent.replace(/\D/g, '')) + delta;
		const shown = Math.max(0, value);
		text.textContent = shown >= 10000 ? shown.toLocaleString(document.documentElement.lang || undefined) : String(shown);
		element.hidden = value <= 0;
	});
}

// the counters of a list of ignorable items: the count of the page and the badges of its menu links
function ignoreCounters(kind) {
	const page = kind === 'update' ? '/updates.html' : '/dlc.html';
	return {
		page: [...document.querySelectorAll('.page-header .page-count')],
		menu: [...document.querySelectorAll(`a[href="${page}"] .nav-count:not(.nav-running), a[href="${page}"] .bottom-badge`)]
	};
}

// ignoreInPlace ignores updates or DLC and takes them off the list without loading the page
// again: they fade out, the counters go down, and a notification offers Undo, which asks the
// server to show them again and brings them back.
//   items: the elements of the list (cards of Updates, tiles of DLC), each with its id
function ignoreInPlace(kind, entries, button) {
	const ids = entries.map(entry => entry.id);
	const params = new URLSearchParams({ kind, ignored: 'true' });
	ids.forEach(id => params.append('id', id));
	setButtonBusy(button, true);
	return postForm('/ignore', params).then(() => {
		setButtonBusy(button, false);
		const counters = ignoreCounters(kind);
		// on DLC, a game whose DLC are all ignored goes as well: the count of the page is of games
		const games = [];
		entries.forEach(entry => {
			entry.element.classList.add('is-leaving');
			entry.element.querySelectorAll('[data-bulk-item]').forEach(box => {
				box.checked = false;
			});
		});
		const leave = () => entries.forEach(entry => {
			entry.element.hidden = true;
			const game = entry.element.closest('.dlc-game');
			if (game) {
				const left = game.querySelectorAll('.dlc-tile:not([hidden])').length;
				const chip = game.querySelector('[data-dlc-missing]');
				if (chip) {
					chip.lastChild.textContent = t('%v DLC missing', left);
				}
				if (!left && !game.hidden) {
					game.hidden = true;
					games.push(game);
				}
			}
			document.dispatchEvent(new CustomEvent('slm:selection-changed'));
		});
		setTimeout(leave, reducedMotion() ? 0 : 260);
		shiftCount(counters.menu, -ids.length);
		const pageDelta = kind === 'update' ? ids.length : 0;
		shiftCount(counters.page, -pageDelta);
		setTimeout(() => shiftCount(counters.page, -games.length), reducedMotion() ? 0 : 270);
		document.dispatchEvent(new CustomEvent('slm:selection-changed'));
		const undo = () => {
			const back = new URLSearchParams({ kind, ignored: 'false' });
			ids.forEach(id => back.append('id', id));
			postForm('/ignore', back).then(() => {
				shiftCount(counters.menu, ids.length);
				shiftCount(counters.page, pageDelta + games.length);
				games.forEach(game => {
					game.hidden = false;
				});
				entries.forEach(entry => {
					entry.element.hidden = false;
					entry.element.classList.add('is-returning');
					requestAnimationFrame(() => requestAnimationFrame(() => entry.element.classList.remove('is-leaving')));
					setTimeout(() => entry.element.classList.remove('is-returning'), 300);
					document.dispatchEvent(new CustomEvent('slm:selection-changed'));
					const game = entry.element.closest('.dlc-game');
					const chip = game && game.querySelector('[data-dlc-missing]');
					if (chip) {
						chip.lastChild.textContent = t('%v DLC missing', game.querySelectorAll('.dlc-tile:not([hidden])').length);
					}
				});
			}).catch(error => showFailure(t('Could not show it again'), error.message, undo));
		};
		const what = kind === 'update'
			? (ids.length === 1 ? t('Update ignored') : t('%v updates ignored', ids.length))
			: (ids.length === 1 ? t('DLC ignored') : t('%v DLC ignored', ids.length));
		showToast('alert-success', 'bi-eye-slash', what, '', { action: { label: t('Undo'), run: undo } });
	}).catch(error => {
		setButtonBusy(button, false);
		showFailure(kind === 'update' ? t('Could not ignore the update') : t('Could not ignore the DLC'), error.message, () => ignoreInPlace(kind, entries, button));
	});
}

// the element of the list an ignore button or a selection box belongs to
function ignoreItem(element) {
	return element.closest('.dlc-tile') || element.closest('.game-grid > .game-card, .game-grid > *');
}

function initIgnoreButtons() {
	document.querySelectorAll('[data-ignore-kind]').forEach(button => button.addEventListener('click', e => {
		e.preventDefault();
		e.stopPropagation();
		// the lists of Updates and DLC change in place; the page of a game is drawn again
		const item = button.closest('.bulk-list') && ignoreItem(button);
		if (item && button.dataset.ignored === 'true') {
			ignoreInPlace(button.dataset.ignoreKind, [{ id: button.dataset.ignoreId, element: item }], button);
			return;
		}
		setButtonBusy(button, true);
		postForm('/ignore', {
			kind: button.dataset.ignoreKind,
			id: button.dataset.ignoreId,
			ignored: button.dataset.ignored
		}).then(() => {
			// the lists and counters are computed on the server
			window.location.reload();
		}).catch(error => {
			setButtonBusy(button, false);
			const what = button.dataset.ignored === 'false' ? t('Could not show it again') : (button.dataset.ignoreKind === 'update' ? t('Could not ignore the update') : t('Could not ignore the DLC'));
			showFailure(what, error.message, () => button.click());
		});
	}));
}

function initNotificationTest() {
	const button = document.getElementById('notificationTest');
	if (!button) {
		return;
	}
	button.addEventListener('click', () => {
		setButtonBusy(button, true);
		// each channel says how it went: green when every one took it, orange when some did not,
		// red when none did, with why for each one that failed
		apiFetch('/notifications/test', { method: 'POST' }).then(response => readJSON(response).then(json => {
			const failed = json.failed || [];
			if (response.ok && failed.length === 0) {
				showToast('alert-success', 'bi-check-circle-fill', json.strongMessage, json.message);
			} else if (response.ok) {
				notificationResults(showToast('alert-warning', 'bi-exclamation-triangle-fill', json.strongMessage, ''), failed);
			} else {
				const error = json.globalError || {};
				notificationResults(showToast('alert-danger', 'bi-exclamation-octagon-fill', error.strongMessage || t('Could not send the test notification'), error.message || t('Unexpected server response (%v).', response.status)), failed);
			}
		})).catch(() => {
			showFailure(t('Could not send the test notification'), t('Could not reach the server.'), () => button.click());
		}).finally(() => {
			setButtonBusy(button, false);
		});
	});
}

// notificationResults lists under a notice the channels that did not take a test, and gives it
// the time of an error to be read.
function notificationResults(toast, failed) {
	if (!toast || failed.length === 0 || toast.querySelector('.notify-results')) {
		return;
	}
	const list = document.createElement('ul');
	list.className = 'notify-results';
	failed.forEach(line => {
		const item = document.createElement('li');
		item.textContent = line;
		list.appendChild(item);
	});
	toast.querySelector('.flex-grow-1').appendChild(list);
	toast.toastDuration = TOAST_ERROR_MS;
	if (toast.isConnected) {
		startToastTimer(toast);
	}
}

const THEME_KEY = 'slm-theme';

