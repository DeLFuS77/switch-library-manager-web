// Settings › Library: the screenshots for offline use. The texts come translated in data-text
// attributes of the page, so nothing here goes through t().
// One of the files joined into resources/static/web.js by scripts/build-js.mjs, in the order of their names.

// fill puts the values in place of the %v of a translated text, in order
function offlineShotsFill(text, ...values) {
	return values.reduce((result, value) => result.replace('%v', value), text || '');
}

function offlineShotsPlan() {
	return apiFetch('/api/screenshots/offline', { cache: 'no-store', headers: { Accept: 'application/json' } })
		.then(response => (response.ok ? readJSON(response) : Promise.reject(new Error(response.statusText))));
}

(function initOfflineShots() {
	const box = document.querySelector('[data-offline-shots]');
	if (!box) {
		return;
	}
	const count = box.querySelector('[data-offline-shots-count]');
	const showCount = plan => {
		if (plan.shots > 0) {
			count.textContent = offlineShotsFill(box.dataset.saved, plan.saved.toLocaleString(document.documentElement.lang), plan.shots.toLocaleString(document.documentElement.lang));
			count.hidden = false;
		}
	};
	offlineShotsPlan().then(showCount).catch(() => {});

	// the dialog is in the section of the settings, whose look would keep it under the page
	const element = document.getElementById('offlineShotsModal');
	document.body.append(element);
	const part = name => element.querySelector(`[data-offline-shots-${name}]`);
	const start = part('start');
	box.querySelector('[data-offline-shots-open]').addEventListener('click', () => {
		part('loading').hidden = false;
		part('plan').hidden = true;
		part('nothing').hidden = true;
		start.disabled = true;
		Modal.getOrCreateInstance(element).show();
		offlineShotsPlan().then(plan => {
			showCount(plan);
			part('loading').hidden = true;
			if (plan.missing === 0) {
				part('nothing').hidden = false;
				return;
			}
			const lang = document.documentElement.lang;
			part('games').textContent = offlineShotsFill(part('games').dataset.text, plan.missingGames.toLocaleString(lang));
			part('missing').textContent = plan.missing.toLocaleString(lang);
			part('estimate').textContent = offlineShotsFill(part('estimate').dataset.text, formatSize(plan.estimate));
			const room = plan.total === 0 || plan.free >= plan.minFree;
			if (plan.total > 0) {
				part('free').textContent = offlineShotsFill(part('free').dataset.text, formatSize(plan.free), formatSize(plan.total));
				part('used').style.width = `${Math.min(100, (plan.total - plan.free) / plan.total * 100)}%`;
				part('add').style.width = `${Math.max(.5, Math.min(100, plan.estimate / plan.total * 100))}%`;
				part('bar').setAttribute('aria-label', part('free').textContent);
			}
			part('bar').hidden = plan.total === 0;
			part('noroom').hidden = room;
			part('running').hidden = !plan.running;
			part('plan').hidden = false;
			start.disabled = !room || plan.running;
		}).catch(error => {
			part('loading').hidden = true;
			Modal.getOrCreateInstance(element).hide();
			showFailure(t('Could not count the screenshots'), error.message);
		});
	});
	start.addEventListener('click', () => {
		setButtonBusy(start, true);
		runAsTask(() => apiFetch('/api/screenshots/offline', { method: 'POST' })).then(response => {
			if (response && !response.ok) {
				return readJSON(response).then(json => {
					throw new Error(netErrorMessage(response, json));
				});
			}
			Modal.getOrCreateInstance(element).hide();
			setButtonBusy(start, false);
		}).catch(error => {
			setButtonBusy(start, false);
			showFailure(t('Could not start the download of the screenshots'), error.message);
		});
	});
})();

// Tasks: the Cancel of the download
document.addEventListener('click', e => {
	const button = e.target.closest('[data-offline-shots-cancel]');
	if (!button) {
		return;
	}
	setButtonBusy(button, true);
	apiFetch('/api/screenshots/offline/cancel', { method: 'POST' }).catch(() => {
		setButtonBusy(button, false);
		showFailure(t('Could not cancel'), t('Could not reach the server.'), () => button.click());
	});
});
