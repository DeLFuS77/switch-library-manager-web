// Motion: counting numbers, covers loading, marks and reveal on scroll.
// One of the files joined into resources/static/web.js by scripts/build-js.mjs, in the order of their names.

const reducedMotion = () => window.matchMedia('(prefers-reduced-motion: reduce)').matches;

// The endless animations (the shimmer of a cover loading, the drift of the numbers, the pulse of
// the ribbons, the auras, the cursor of the cards...) stand still while their element is out of
// the window, and go on where they were when it comes back: what is seen does not change, and
// the browser does not work for what nobody sees, on a phone or a TV above all. Animations that
// start later (a cover that starts loading, a task that starts) are found when they start.
function initPauseOffscreen() {
	if (!('IntersectionObserver' in window) || !document.getAnimations) {
		return;
	}
	const observer = new IntersectionObserver(entries => {
		entries.forEach(entry => {
			entry.target.toggleAttribute('data-offscreen', !entry.isIntersecting);
		});
	}, { rootMargin: '100px' });
	const observed = new WeakSet();
	const watch = animations => {
		animations.forEach(animation => {
			const target = animation.effect && animation.effect.target;
			if (!target || observed.has(target) || animation.effect.getTiming().iterations !== Infinity) {
				return;
			}
			// the header stays at the top: its animations are always in sight
			if (target.closest('.app-header, .bottom-nav, .modal')) {
				return;
			}
			observed.add(target);
			observer.observe(target);
		});
	};
	watch(document.getAnimations());
	// an animation that starts later: only its element is looked at, once a frame at most
	const started = new Set();
	let frame = 0;
	document.addEventListener('animationstart', event => {
		const target = event.target;
		if (!(target instanceof Element) || observed.has(target) || !target.getAnimations) {
			return;
		}
		started.add(target);
		if (!frame) {
			frame = requestAnimationFrame(() => {
				frame = 0;
				started.forEach(element => watch(element.getAnimations({ subtree: true })));
				started.clear();
			});
		}
	}, true);
}

// numbers count up from zero when the page opens, and a gleam crosses each one at the end. Only
// the numbers of the cards: data-count is also on boxes (the rest of the files of Compress
// and Space), where it is not a number to show.
function initCountUp() {
	if (reducedMotion()) {
		return;
	}
	document.querySelectorAll('.stat-value[data-count]').forEach(element => {
		const target = Number(element.dataset.count);
		if (!Number.isFinite(target) || target <= 0) {
			return;
		}
		const duration = 700;
		const start = performance.now();
		const format = new Intl.NumberFormat(document.documentElement.lang || undefined);
		const step = now => {
			const progress = Math.min(1, (now - start) / duration);
			// ease out
			const value = Math.round(target * (1 - Math.pow(1 - progress, 3)));
			element.textContent = format.format(value);
			if (progress < 1) {
				requestAnimationFrame(step);
			}
		};
		element.textContent = '0';
		requestAnimationFrame(step);
		// hidden tabs pause animation frames: the right number is always shown in the end
		setTimeout(() => {
			element.textContent = format.format(target);
			gleam(element);
		}, duration + 100);
	});
}

// a gleam of light crosses a number once
function gleam(element) {
	if (document.hidden) {
		return;
	}
	element.classList.remove('is-gleaming');
	void element.offsetWidth;
	element.classList.add('is-gleaming');
	element.addEventListener('animationend', () => element.classList.remove('is-gleaming'), { once: true });
}

// the tick of a success, drawn as a line by the styles (.slm-tick)
function drawnTick() {
	const holder = document.createElement('span');
	holder.innerHTML = '<svg class="slm-tick" viewBox="0 0 44 44" aria-hidden="true" focusable="false"><circle cx="22" cy="22" r="20"/><path d="M13 23l6 6 12-13"/></svg>';
	return holder.firstChild;
}

// the tick of a checkbox ticked by hand is drawn (not of a switch, whose knob springs instead)
function initDrawnChecks() {
	if (reducedMotion()) {
		return;
	}
	document.addEventListener('change', e => {
		const box = e.target;
		if (!(box instanceof HTMLInputElement) || box.type !== 'checkbox' || !box.checked || !box.classList.contains('form-check-input') || box.closest('.form-switch')) {
			return;
		}
		box.classList.remove('is-ticking');
		void box.offsetWidth;
		box.classList.add('is-ticking');
	});
	document.addEventListener('animationend', e => {
		if (e.animationName === 'slm-check-draw') {
			e.target.classList.remove('is-ticking');
		}
	});
}

// The rows of a list come in from the left, 25ms apart: the first ten of them that show, the
// others at once. Every time a group (<details>) opens, and on the lists of Issues and Compress.
const SLIDING_ROWS = '.op-row, .file-row, .item-row';

function slideRowsIn(rows) {
	if (reducedMotion()) {
		return;
	}
	const shown = [...rows].filter(row => row.getClientRects().length > 0).slice(0, 10);
	shown.forEach(row => row.classList.remove('is-sliding-in'));
	if (!shown.length) {
		return;
	}
	void shown[0].offsetWidth;
	shown.forEach((row, i) => {
		row.style.setProperty('--row-i', i);
		row.classList.add('is-sliding-in');
	});
}

function initSlideRows() {
	if (reducedMotion()) {
		return;
	}
	// toggle does not bubble: it is caught on its way down. The rows of a group are often made
	// when it opens, after this: they are looked for just before the next frame.
	document.addEventListener('toggle', e => {
		const details = e.target;
		if (!(details instanceof HTMLDetailsElement) || !details.open || details.closest('[data-live-tasks]')) {
			return;
		}
		requestAnimationFrame(() => slideRowsIn(details.querySelectorAll(SLIDING_ROWS)));
	}, true);
	document.addEventListener('animationend', e => {
		if (e.animationName === 'slm-row-in') {
			e.target.classList.remove('is-sliding-in');
		}
	});
	const page = document.body.dataset.page;
	const lists = page === 'issues' ? '.item-list > .item-row' : page === 'compress' ? '.file-list .file-row' : null;
	if (lists) {
		const below = window.innerHeight;
		slideRowsIn([...document.querySelectorAll(lists)].filter(row => !row.closest('details:not([open])') && row.getBoundingClientRect().top < below));
	}
}

// The chips of the filters of the Library: a chip that was not there on the page before pops
// in, and the count of the Filters button gives a beat when their number changed; a chip
// taken away shrinks before the page without it opens.
function initFilterChips() {
	if (!document.querySelector('.filter-word')) {
		return;
	}
	const chips = [...document.querySelectorAll('.active-filter')];
	const labels = chips.map(chip => chip.textContent.trim());
	const key = 'slm-chips:' + location.pathname;
	let before = null;
	try {
		before = JSON.parse(sessionStorage.getItem(key));
		sessionStorage.setItem(key, JSON.stringify(labels));
	} catch (e) {}
	if (reducedMotion()) {
		return;
	}
	if (Array.isArray(before)) {
		chips.forEach((chip, i) => chip.classList.toggle('is-new', !before.includes(labels[i])));
		const badge = document.querySelector('.filter-badge');
		if (badge && before.length !== labels.length) {
			badge.classList.add('is-bumping');
		}
	}
	chips.forEach(chip => chip.addEventListener('click', e => {
		if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) {
			return;
		}
		e.preventDefault();
		chip.classList.remove('is-new');
		chip.classList.add('is-leaving');
		setTimeout(() => {
			window.location.href = chip.href;
		}, 150);
	}));
	// back to this page from the cache of the browser: the chip is there again
	window.addEventListener('pageshow', e => {
		if (e.persisted) {
			chips.forEach(chip => chip.classList.remove('is-leaving'));
		}
	});
}

// countUpText makes the numbers in the text of an element count up from zero, keeping their
// decimals and their separator, and ends with the text as it was
function countUpText(element, duration = 900) {
	const nodes = [];
	const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
	while (walker.nextNode()) {
		if (/\d/.test(walker.currentNode.nodeValue)) {
			nodes.push({ node: walker.currentNode, text: walker.currentNode.nodeValue });
		}
	}
	if (!nodes.length) {
		return;
	}
	const number = /\d+(?:([.,])(\d+))?/g;
	// a screen reader reads the figure once, when it has stopped counting
	const live = element.closest('[aria-live]');
	if (live) {
		live.setAttribute('aria-busy', 'true');
	}
	const start = performance.now();
	const step = now => {
		const progress = Math.min(1, (now - start) / duration);
		const eased = 1 - Math.pow(1 - progress, 3);
		nodes.forEach(({ node, text }) => {
			node.nodeValue = progress >= 1 ? text : text.replace(number, (match, separator, decimals) => {
				const value = (Number(match.replace(',', '.')) * eased).toFixed(decimals ? decimals.length : 0);
				return separator ? value.replace('.', separator) : value;
			});
		});
		if (progress < 1) {
			requestAnimationFrame(step);
		}
	};
	requestAnimationFrame(step);
	setTimeout(() => {
		nodes.forEach(({ node, text }) => {
			node.nodeValue = text;
		});
		if (live) {
			live.removeAttribute('aria-busy');
		}
	}, duration + 100);
}

// The moment a long work ends well (Organize applied, a compression or a pack done): the card
// pops, a ring of the blue of work fades from its edge and one gleam crosses it, its figure
// counts up and the share saved fills in again. Nothing of it with less motion.
function playSuccessMoment(card, figure) {
	if (!card || reducedMotion() || document.hidden) {
		return;
	}
	card.querySelectorAll(':scope > .success-glow, :scope > .success-gleam').forEach(element => element.remove());
	card.classList.remove('is-success-moment');
	void card.offsetWidth;
	const glow = document.createElement('span');
	glow.className = 'success-glow';
	const shine = document.createElement('span');
	shine.className = 'success-gleam';
	[glow, shine].forEach(element => element.setAttribute('aria-hidden', 'true'));
	card.append(glow, shine);
	card.classList.add('is-success-moment');
	card.querySelectorAll('.saving-bar').forEach(bar => {
		const saved = bar.lastElementChild;
		if (saved) {
			saved.style.transformOrigin = 'left center';
			saved.style.animation = 'slm-grow-x 1s .2s ease-out both';
		}
	});
	if (figure) {
		countUpText(figure);
	}
	setTimeout(() => {
		glow.remove();
		shine.remove();
		card.classList.remove('is-success-moment');
	}, 1700);
}

// The cards of a grid that show on the first screen come in row after row, 50ms apart; the
// others are simply there. Run as soon as the script is read: a page the browser has already
// painted, or one opened again with the back button, keeps its cards still.
function initGridEntrance() {
	if (reducedMotion() || document.documentElement.classList.contains('is-returning')) {
		return;
	}
	if (performance.getEntriesByType && performance.getEntriesByType('paint').length) {
		return;
	}
	const below = window.innerHeight;
	document.querySelectorAll('.game-grid, .save-list').forEach(grid => {
		const items = [...grid.children];
		if (!items.length || !grid.getClientRects().length) {
			return;
		}
		const firstTop = items[0].getBoundingClientRect().top;
		if (firstTop >= below) {
			return;
		}
		// the cards in a row: those until the first one lower than the first
		let perRow = items.findIndex(item => item.getBoundingClientRect().top > firstTop + 1);
		if (perRow <= 0) {
			perRow = items.length;
		}
		let last = 0;
		for (let i = 0; i < items.length; i++) {
			if (items[i].getBoundingClientRect().top >= below) {
				break;
			}
			const row = Math.floor(i / perRow);
			items[i].style.setProperty('--entrance-row', row);
			items[i].classList.add('is-entrance-card');
			last = row;
		}
		grid.classList.add('is-entering');
		// once in, they stay: the grid hidden and shown again (the views) does not replay it
		setTimeout(() => grid.classList.remove('is-entering'), 450 + last * 50 + 100);
	});
}
initGridEntrance();

// covers fade in once loaded, with a shimmer meanwhile
function initCoverLoading() {
	document.querySelectorAll('.game-cover img').forEach(image => {
		if (image.complete) {
			return;
		}
		image.classList.add('is-loading');
		const done = () => image.classList.remove('is-loading');
		image.addEventListener('load', done, { once: true });
		image.addEventListener('error', done, { once: true });
	});
}

// The star of the favorites, the heart of the wishlist and the cartridge of "I have it" change at
// once, with a little pop, and the server is told; if it fails they go back. The buttons with a
// label (the game page) reload the page, which shows the change in more places.
const MARKS = {
	fav: { url: '/favorites', field: 'favorite', state: 'favorite', on: 'bi-star-fill', off: 'bi-star', active: 'is-favorite', card: 'is-fav-card', add: 'Add to favorites', remove: 'Remove from favorites' },
	wish: { url: '/wishlist', field: 'wanted', state: 'wished', on: 'bi-heart-fill', off: 'bi-heart', active: 'is-wished', card: 'is-wish-card', add: 'Add to the wishlist', remove: 'Remove from the wishlist' },
	// the cartridge is drawn: empty while not marked, with a tick once marked
	own: { url: '/owned', field: 'owned', state: 'owned', on: '#own-on', off: '#own-off', active: 'is-owned', card: 'is-owned-card', add: 'I have it, without the file', remove: 'I have it (click to take it away)' },
};

function setMark(button, mark, marked) {
	button.dataset[mark.state] = String(marked);
	button.setAttribute('aria-pressed', String(marked));
	button.classList.toggle(mark.active, marked);
	// the card of a favorite, of a game on the wishlist or of a game one has, has its look
	const card = button.closest('.game-card');
	if (card) {
		card.classList.toggle(mark.card, marked);
	}
	button.title = t(marked ? mark.remove : mark.add);
	const icon = button.querySelector('.bi');
	if (icon) {
		icon.classList.toggle(mark.on, marked);
		icon.classList.toggle(mark.off, !marked);
	}
	const drawn = button.querySelector('svg use');
	if (drawn) {
		drawn.setAttribute('href', marked ? mark.on : mark.off);
	}
}

function initMarks() {
	Object.entries(MARKS).forEach(([key, mark]) => {
		document.querySelectorAll(`[data-${key}]`).forEach(button => {
			button.addEventListener('click', e => {
				e.preventDefault();
				e.stopPropagation();
				const id = button.dataset[key];
				const marked = button.dataset[mark.state] !== 'true';
				const labelled = button.textContent.trim() !== '' && !button.querySelector('.visually-hidden');
				if (labelled) {
					button.disabled = true;
					postForm(mark.url, { id, [mark.field]: String(marked) })
						.then(() => window.location.reload())
						.catch(() => {
							button.disabled = false;
						});
					return;
				}
				// every button of the same game on the page
				const buttons = [...document.querySelectorAll(`[data-${key}="${CSS.escape(id)}"]`)];
				buttons.forEach(other => setMark(other, mark, marked));
				playSound(marked ? 'on' : 'off');
				if (!reducedMotion()) {
					button.classList.remove('is-popping');
					void button.offsetWidth;
					button.classList.add('is-popping');
				}
				postForm(mark.url, { id, [mark.field]: String(marked) })
					.then(() => {
						// a game one has leaves the wishlist
						if (key === 'own' && marked) {
							document.querySelectorAll(`[data-wish="${CSS.escape(id)}"]`).forEach(heart => setMark(heart, MARKS.wish, false));
						}
					})
					.catch(() => buttons.forEach(other => setMark(other, mark, !marked)));
			});
		});
	});
}

// what is below the screen at the load waits until it scrolls into view: its animations (bars,
// rings, cards that come up) start then, instead of running unseen
function initRevealOnScroll() {
	if (!('IntersectionObserver' in window) || reducedMotion()) {
		return;
	}
	const below = window.innerHeight;
	const items = [...document.querySelectorAll('main .surface, main .saga-card')]
		.filter(element => !element.closest('.is-waiting') && element.getBoundingClientRect().top > below);
	if (!items.length) {
		return;
	}
	const observer = new IntersectionObserver(entries => {
		entries.forEach(entry => {
			if (entry.isIntersecting) {
				entry.target.classList.remove('is-waiting');
				observer.unobserve(entry.target);
			}
		});
	}, { rootMargin: '0px 0px -8% 0px' });
	items.forEach(element => {
		element.classList.add('is-waiting');
		observer.observe(element);
	});
}

// Short sounds of a console menu, made by the browser (no sound file): a tick to move, two
// notes up to open, two down to go back, a chime when a task ends. Off unless turned on, on
// each device, from the menu of the header.
const SOUND_KEY = 'slm-sounds';
const SOUNDS = {
	move: [[1320, 0, .045, 'triangle', .03]],
	open: [[660, 0, .07, 'triangle', .045], [990, .06, .09, 'triangle', .045]],
	back: [[880, 0, .07, 'triangle', .04], [587, .06, .09, 'triangle', .04]],
	on: [[784, 0, .06, 'sine', .05], [1175, .05, .09, 'sine', .05]],
	off: [[1175, 0, .06, 'sine', .04], [784, .05, .09, 'sine', .04]],
	done: [[784, 0, .12, 'sine', .045], [988, .1, .12, 'sine', .045], [1319, .2, .22, 'sine', .045]],
};
let soundContext = null;

