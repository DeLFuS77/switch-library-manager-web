// Card tilt, grid and list views, and the filters kept per page.
// One of the files joined into resources/static/web.js by scripts/build-js.mjs, in the order of their names.

// cards tilt slightly towards the pointer
function initCardTilt() {
	if (reducedMotion() || !window.matchMedia('(hover: hover) and (pointer: fine)').matches) {
		return;
	}
	document.querySelectorAll('.game-card').forEach(card => {
		card.addEventListener('pointermove', e => {
			const box = card.getBoundingClientRect();
			const x = (e.clientX - box.left) / box.width - .5;
			const y = (e.clientY - box.top) / box.height - .5;
			card.style.setProperty('--tilt-x', `${(-y * 6).toFixed(2)}deg`);
			card.style.setProperty('--tilt-y', `${(x * 6).toFixed(2)}deg`);
			card.classList.add('is-tilting');
		});
		card.addEventListener('pointerleave', () => {
			card.classList.remove('is-tilting');
			card.style.removeProperty('--tilt-x');
			card.style.removeProperty('--tilt-y');
		});
	});
}

// the Tasks page by bars or by covers, remembered by the browser
function initTaskView() {
	const list = document.getElementById('taskList');
	const buttons = document.querySelectorAll('[data-task-view]');
	if (!list || !buttons.length) {
		return;
	}
	const apply = view => {
		list.classList.toggle('tasks-by-covers', view === 'covers');
		buttons.forEach(button => {
			const active = button.dataset.taskView === view;
			button.classList.toggle('active', active);
			button.setAttribute('aria-pressed', active ? 'true' : 'false');
		});
	};
	let view = 'bars';
	try {
		view = localStorage.getItem('slm-task-view') || 'bars';
	} catch (e) {
		// storage may be blocked, the bars are shown
	}
	apply(view);
	buttons.forEach(button => button.addEventListener('click', () => {
		apply(button.dataset.taskView);
		try {
			localStorage.setItem('slm-task-view', button.dataset.taskView);
		} catch (e) {
			// not remembered
		}
	}));
}

// The level of a check of the files on the Issues page, remembered by the browser: the
// signatures, the hashes or both, chosen in the menu of the arrow next to Check new files, where
// each one says what it does. The buttons of the check send it (see the [data-verify] buttons).
const VERIFY_LEVEL_KEY = 'slm-verify-level';

function initVerifyLevel() {
	const levels = Array.from(document.querySelectorAll('input[name="verify_level"]'));
	if (!levels.length) {
		return;
	}
	let saved = null;
	try {
		saved = localStorage.getItem(VERIFY_LEVEL_KEY);
	} catch (e) {
		// storage may be blocked: the level checked in the page, both
	}
	const chosen = levels.find(level => level.value === saved);
	if (chosen) {
		chosen.checked = true;
	}
	levels.forEach(level => level.addEventListener('change', () => {
		try {
			localStorage.setItem(VERIFY_LEVEL_KEY, level.value);
		} catch (e) {
			// not remembered
		}
	}));
}

// The parts of the Tasks page (running, queue, history) fold with a click on their title and
// stay as they were left, in this browser: also when the list is drawn again as tasks go on
// (initLiveTasks calls applyTaskSections).
const TASK_SECTIONS_KEY = 'slm-task-sections';

function foldedTaskSections() {
	try {
		return JSON.parse(localStorage.getItem(TASK_SECTIONS_KEY) || '{}');
	} catch (e) {
		return {};
	}
}

function applyTaskSections(list) {
	const folded = foldedTaskSections();
	list.querySelectorAll('details[data-task-section]').forEach(section => {
		section.open = !folded[section.dataset.taskSection];
	});
}

function initTaskSections() {
	const list = document.getElementById('taskList');
	if (!list) {
		return;
	}
	applyTaskSections(list);
	// toggle does not bubble: it is heard on its way down
	list.addEventListener('toggle', e => {
		const section = e.target;
		if (!section.matches || !section.matches('details[data-task-section]')) {
			return;
		}
		const folded = foldedTaskSections();
		if (section.open) {
			delete folded[section.dataset.taskSection];
		} else {
			folded[section.dataset.taskSection] = true;
		}
		try {
			localStorage.setItem(TASK_SECTIONS_KEY, JSON.stringify(folded));
		} catch (e) {
			// not remembered
		}
	}, true);
}

const VIEW_STORAGE_KEY = 'slm-view';

// large or small covers, remembered by the browser
function initViewToggle() {
	const buttons = document.querySelectorAll('[data-view]');
	if (!buttons.length) {
		return;
	}

	// the table is of the Library (#240), Missing ones and the Wishlist (#263): elsewhere the covers show
	const table = document.querySelector('[data-game-table]');
	// the Library has only the view the server was told of by the cookie slm-view, the table or
	// the covers: the other one comes with a reload
	const hasTable = !!document.querySelector('[data-view="table"]');
	const elsewhere = document.querySelector('[data-view-elsewhere]');
	const needsReload = view => !!elsewhere && (view === 'table') === (elsewhere.dataset.viewElsewhere === 'table');
	const cookieSays = view => (view === 'table') === /(?:^|;\s*)slm-view=table(?:;|$)/.test(document.cookie);
	const remember = view => {
		try {
			localStorage.setItem(VIEW_STORAGE_KEY, view);
		} catch (e) {
			// not remembered
		}
		if (hasTable) {
			document.cookie = view === 'table' ? 'slm-view=table; path=/; max-age=31536000; SameSite=Lax' : 'slm-view=; path=/; max-age=0; SameSite=Lax';
		}
	};
	// shows view, loading the page again when it is not on it (and the cookie could be set, so the
	// page comes with it)
	const show = view => {
		if (needsReload(view) && cookieSays(view)) {
			window.location.reload();
			return;
		}
		apply(view);
	};
	const apply = view => {
		if (view === 'table' && !table) {
			view = 'cards';
		}
		// the table alone on the page, the cookie not kept by the browser
		if (view !== 'table' && table && !document.querySelector('.game-grid')) {
			view = 'table';
		}
		document.querySelectorAll('.game-grid').forEach(grid => {
			grid.classList.toggle('is-compact', view === 'compact');
			grid.hidden = view === 'table';
		});
		if (table) {
			table.hidden = view !== 'table';
		}
		buttons.forEach(button => {
			const active = button.dataset.view === view;
			button.classList.toggle('active', active);
			button.setAttribute('aria-pressed', active ? 'true' : 'false');
		});
	};

	let view = 'cards';
	try {
		view = localStorage.getItem(VIEW_STORAGE_KEY) || 'cards';
	} catch (e) {
		// storage may be blocked, the default view is used
	}
	// the view chosen before the page had only one of them: the cookie is set the first time
	if (needsReload(view)) {
		remember(view);
	}
	show(view);

	buttons.forEach(button => button.addEventListener('click', () => {
		remember(button.dataset.view);
		show(button.dataset.view);
	}));
}

// The filters of each list are remembered by the browser: coming back to a list from another
// page (the menu, a game page) shows it with its order and filters, from its first page and
// without a search made before (going back keeps it, from the history of the browser). On the
// list itself, removing the filters shows everything.
const FILTER_PAGES = ['/index.html', '/updates.html', '/dlc.html', '/missing.html'];

function listPath(pathname) {
	return pathname === '/' ? '/index.html' : pathname;
}

// filtersOf is the query of a list without its page and its search: going back to a list
// starts at its first page, with its order and filters, and a search made before is not kept
function filtersOf(query) {
	const params = new URLSearchParams(query);
	params.delete('page');
	params.delete('q');
	const rest = params.toString();
	return rest ? '?' + rest : '';
}

function storedFilters(path) {
	try {
		return filtersOf(localStorage.getItem('slm-filters:' + path) || '');
	} catch (e) {
		return '';
	}
}

// restoreFilters returns true when the page is replaced by the remembered filters.
function restoreFilters() {
	const path = listPath(window.location.pathname);
	if (!FILTER_PAGES.includes(path)) {
		return false;
	}
	const key = 'slm-filters:' + path;
	let from = '';
	try {
		const referrer = new URL(document.referrer);
		if (referrer.origin === window.location.origin) {
			from = listPath(referrer.pathname);
		}
	} catch (e) {
		// no referrer
	}
	try {
		const query = window.location.search;
		if (!query && from !== path) {
			const stored = storedFilters(path);
			if (stored) {
				window.location.replace(path + stored);
				return true;
			}
		}
		localStorage.setItem(key, filtersOf(query));
	} catch (e) {
		// storage is not available: the lists start without filters
	}
	return false;
}

// linkRememberedFilters makes the links to the other lists carry their remembered filters:
// the list opens filtered at once, instead of opening and then loading again with them. The
// links to the list shown stay as they are, to show it without filters.
function linkRememberedFilters() {
	const here = listPath(window.location.pathname);
	document.querySelectorAll('a[href]').forEach(link => {
		const href = link.getAttribute('href');
		if (href === here || !FILTER_PAGES.includes(listPath(href))) {
			return;
		}
		const stored = storedFilters(listPath(href));
		if (stored) {
			link.setAttribute('href', listPath(href) + stored);
		}
	});
}

// Page tabs: the parts of a long page (Organize, Compress) one at a time, like the tabs of a
// folder, instead of one under the other. The tab shown is in the address (#name), so a reload
// or a link opens it again; a link to a field of a tab (#its id) opens its tab, at the field. A
// panel shown tells it (slm:tab-shown), for what it loads then.
function initPageTabs() {
	document.querySelectorAll('[data-page-tabs]').forEach(list => {
		const tabs = [...list.querySelectorAll('[role="tab"]')];
		if (tabs.length === 0) {
			return;
		}
		const show = (tab, focus, remember) => {
			tabs.forEach(other => {
				const selected = other === tab;
				other.setAttribute('aria-selected', String(selected));
				other.tabIndex = selected ? 0 : -1;
				other.classList.toggle('active', selected);
				const panel = document.getElementById(other.getAttribute('aria-controls'));
				if (panel) {
					const wasHidden = panel.hidden;
					panel.hidden = !selected;
					if (selected && wasHidden) {
						panel.dispatchEvent(new CustomEvent('slm:tab-shown'));
					}
				}
			});
			// on phones the row scrolls sideways: the tab shown comes into view
			if (typeof tab.scrollIntoView === 'function') {
				tab.scrollIntoView({ block: 'nearest', inline: 'nearest' });
			}
			if (focus) {
				tab.focus();
			}
			if (remember) {
				history.replaceState(history.state, '', '#' + tab.dataset.tab);
			}
		};
		const named = tabs.find(tab => '#' + tab.dataset.tab === window.location.hash);
		const field = !named && window.location.hash.length > 1 && document.getElementById(window.location.hash.slice(1));
		const holder = field && tabs.find(tab => document.getElementById(tab.getAttribute('aria-controls'))?.contains(field));
		show(named || holder || tabs.find(tab => tab.getAttribute('aria-selected') === 'true') || tabs[0], false, false);
		if (holder) {
			field.scrollIntoView();
			field.focus({ preventScroll: true });
		}
		tabs.forEach((tab, i) => {
			tab.addEventListener('click', () => show(tab, false, true));
			// the arrows go from tab to tab, as in the tabs of the system
			tab.addEventListener('keydown', e => {
				const next = {
					ArrowRight: tabs[(i + 1) % tabs.length],
					ArrowLeft: tabs[(i - 1 + tabs.length) % tabs.length],
					Home: tabs[0],
					End: tabs[tabs.length - 1],
				}[e.key];
				if (next) {
					e.preventDefault();
					show(next, true, true);
				}
			});
		});
		pageTabsOverflow(list);
	});
}

// a row of tabs wider than the screen fades at the edge that has more, with an arrow that scrolls
// to it (a mouse has no other sign that it scrolls sideways); the arrows of the keyboard already
// go from tab to tab, so the buttons are for pointers only
function pageTabsOverflow(list) {
	const wrap = document.createElement('div');
	wrap.className = 'page-tabs-wrap';
	list.before(wrap);
	wrap.append(list);
	const arrow = direction => {
		const button = document.createElement('button');
		button.type = 'button';
		button.className = `page-tabs-more is-${direction}`;
		button.tabIndex = -1;
		button.setAttribute('aria-hidden', 'true');
		button.innerHTML = `<span class="bi bi-chevron-${direction}"></span>`;
		button.addEventListener('click', () => {
			list.scrollBy({ left: (direction === 'right' ? 1 : -1) * list.clientWidth * .7, behavior: reducedMotion() ? 'auto' : 'smooth' });
		});
		wrap.append(button);
		return button;
	};
	arrow('left');
	arrow('right');
	const update = () => {
		const end = list.scrollWidth - list.clientWidth;
		wrap.classList.toggle('has-before', list.scrollLeft > 2);
		wrap.classList.toggle('has-after', list.scrollLeft < end - 2);
	};
	list.addEventListener('scroll', update, { passive: true });
	if ('ResizeObserver' in window) {
		new ResizeObserver(update).observe(list);
	}
	update();
}
const TABLE_COLUMNS_KEY = 'slm-table-columns';

// the table of the Library (#240), of Missing ones and of the Wishlist (#263): the columns chosen,
// remembered by the browser for each table, and a click on a row opens the page of its game
function initGameTable() {
	const view = document.querySelector('[data-game-table]');
	if (!view) {
		return;
	}
	const columnsKey = view.dataset.columnsKey || TABLE_COLUMNS_KEY;
	const table = view.querySelector('.game-table');
	const boxes = [...view.querySelectorAll('[data-table-column]')];

	const show = chosen => {
		boxes.forEach(box => {
			const shown = chosen.includes(box.dataset.tableColumn);
			box.checked = shown;
			table.classList.toggle('hide-' + box.dataset.tableColumn, !shown);
		});
	};
	const defaults = () => boxes.filter(box => box.hasAttribute('data-default')).map(box => box.dataset.tableColumn);
	const save = chosen => {
		try {
			localStorage.setItem(columnsKey, JSON.stringify(chosen));
		} catch (e) {
			// not remembered
		}
	};

	let chosen = defaults();
	try {
		const kept = JSON.parse(localStorage.getItem(columnsKey) || 'null');
		if (Array.isArray(kept)) {
			chosen = kept.filter(key => typeof key === 'string');
		}
	} catch (e) {
		// storage may be blocked or hold something else: the columns by default show
	}
	show(chosen);

	boxes.forEach(box => box.addEventListener('change', () => {
		chosen = boxes.filter(other => other.checked).map(other => other.dataset.tableColumn);
		show(chosen);
		save(chosen);
	}));
	view.querySelector('[data-table-columns-reset]')?.addEventListener('click', () => {
		chosen = defaults();
		show(chosen);
		save(chosen);
	});

	// a game with updates or DLC opens its titles in rows under it, and one button opens or
	// closes them all (#240)
	const toggles = [...table.querySelectorAll('[data-table-toggle]')];
	const expandAll = view.querySelector('[data-table-expand-all]');
	const expand = (toggle, open) => {
		toggle.setAttribute('aria-expanded', String(open));
		table.querySelectorAll('tr[data-part-of="' + toggle.dataset.tableToggle + '"]').forEach(row => {
			row.hidden = !open;
		});
	};
	const allOpen = () => toggles.length > 0 && toggles.every(toggle => toggle.getAttribute('aria-expanded') === 'true');
	const showExpandAll = () => {
		if (!expandAll) {
			return;
		}
		const open = allOpen();
		expandAll.hidden = toggles.length === 0;
		expandAll.querySelector('[data-expand-label]').hidden = open;
		expandAll.querySelector('[data-collapse-label]').hidden = !open;
	};
	toggles.forEach(toggle => toggle.addEventListener('click', () => {
		expand(toggle, toggle.getAttribute('aria-expanded') !== 'true');
		showExpandAll();
	}));
	expandAll?.addEventListener('click', () => {
		const open = !allOpen();
		toggles.forEach(toggle => expand(toggle, open));
		showExpandAll();
	});
	showExpandAll();

	// the whole row opens the game, as its name does; a link, a button or selected text of the
	// row keep their own click
	table.addEventListener('click', e => {
		const row = e.target.closest('tr[data-href]');
		if (!row || e.target.closest('a, button, input, label') || String(window.getSelection())) {
			return;
		}
		if (e.ctrlKey || e.metaKey || e.button === 1) {
			window.open(row.dataset.href, '_blank', 'noopener');
		} else {
			window.location.href = row.dataset.href;
		}
	});
}
