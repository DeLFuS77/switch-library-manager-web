// Starts everything once the page is loaded.
// One of the files joined into resources/static/web.js by scripts/build-js.mjs, in the order of their names.

document.addEventListener('DOMContentLoaded', () => {
	if (restoreFilters()) {
		return;
	}
	linkRememberedFilters();
	const tooltipTriggerList = document.querySelectorAll('[data-bs-toggle="tooltip"]');
	[...tooltipTriggerList].map(tooltipTriggerEl => new Tooltip(tooltipTriggerEl));

	const sync = document.getElementById('sync');
	document.querySelectorAll('#sync, [data-sync-action]').forEach(link => {
		link.addEventListener('click', e => {
			e.preventDefault();
			startSync(sync.href);
		});
	});

	// a synchronization was already running when the page was rendered
	if (document.getElementById(SYNC_ALERT_ID)) {
		setSyncBusy(true);
		watchSync();
	}

	document.querySelectorAll('#settingsForm, #organizeForm, #portalForm').forEach(form => {
		form.addEventListener('submit', e => {
			e.preventDefault();
			onSubmit(form);
		});
	});

	initFlashMessages();
	initSaveWhenChanged();
	initKeysUpload();
	initPageTabs();
	initOrganize();
	initInbox();
	initInboxDelete();
	initUndoOrganize();
	initIgnoreButtons();
	initLibraryBulk();
	initCollections();
	initTitleEdit();
	initSdPlanner();
	initIgnoreTypes();
	initViewToggle();
	initGameTable();
	initTaskView();
	initVerifyLevel();
	initTaskSections();
	initLiveTasks();
	initCompress();
	initHoverHelp();
	initRecommendationsFold();
	initFilterPanelRoom();

	// the answer of a backup request; one that is not JSON (a file too large for the server,
	// a proxy in between) is still an answer, with its status
	const readBackupAnswer = response => response.json()
		.catch(() => ({ globalError: { message: t('Unexpected server response (%v).', response.status) } }))
		.then(json => ({ ok: response.ok, json }));
	const backupFailed = (what, json) => {
		const error = (json && json.globalError) || {};
		showFailure(error.strongMessage || what, error.message || t('Could not reach the server.'));
	};

	const restoreForm = document.getElementById('restoreForm');
	if (restoreForm) {
		restoreForm.addEventListener('submit', async e => {
			e.preventDefault();
			const button = restoreForm.querySelector('[type=submit]');
			const file = restoreForm.querySelector('input[type=file]');
			if (!await confirmDialog({ title: button.dataset.confirm, list: file && file.files.length ? [file.files[0].name] : [], danger: true, confirmLabel: button.textContent.trim() })) {
				return;
			}
			setButtonBusy(button, true);
			fetch('/backup/restore', { method: 'POST', body: new FormData(restoreForm) })
				.then(readBackupAnswer)
				.then(({ ok, json }) => {
					setButtonBusy(button, false);
					if (ok) {
						insertAlert(mainContainer(), 'alert-success', 'bi-check-circle-fill', json.strongMessage, json.message);
						setTimeout(() => window.location.reload(), 1500);
					} else {
						backupFailed(t('Could not restore the backup'), json);
					}
				})
				.catch(() => {
					setButtonBusy(button, false);
					backupFailed(t('Could not restore the backup'));
				});
		});
	}

	// copies of the configuration kept by the app: make one now, or restore one
	document.querySelectorAll('[data-auto-backup], [data-auto-restore]').forEach(button => {
		button.addEventListener('click', async () => {
			const name = button.dataset.autoRestore;
			if (name && !await confirmDialog({ title: button.dataset.confirm, list: [name], danger: true, confirmLabel: button.textContent.trim() || t('Restore') })) {
				return;
			}
			const what = name ? t('Could not restore the backup') : t('Could not make the backup');
			setButtonBusy(button, true);
			fetch(name ? `/backup/auto/${encodeURIComponent(name)}/restore` : '/backup/auto', { method: 'POST' })
				.then(readBackupAnswer)
				.then(({ ok, json }) => {
					if (ok) {
						insertAlert(mainContainer(), 'alert-success', 'bi-check-circle-fill', json.strongMessage, json.message);
						setTimeout(() => window.location.reload(), 1500);
					} else {
						setButtonBusy(button, false);
						backupFailed(what, json);
					}
				})
				.catch(() => {
					setButtonBusy(button, false);
					backupFailed(what);
				});
		});
	});

	// the quarantine: put a file back, delete one or all of them for good; its options show
	// only while it is on
	const quarantine = document.querySelector('[data-quarantine]');
	if (quarantine) {
		const keep = quarantine.querySelector('[data-quarantine-keep]');
		const showOptions = () => quarantine.querySelectorAll('[data-quarantine-on]').forEach(part => {
			part.hidden = keep.value === '';
		});
		keep.addEventListener('change', showOptions);
		showOptions();
		quarantine.addEventListener('click', async e => {
			const button = e.target.closest('[data-quarantine-restore], [data-quarantine-delete], [data-quarantine-empty]');
			if (!button) {
				return;
			}
			const action = button.dataset.quarantineRestore ? 'restore' : button.dataset.quarantineDelete ? 'delete' : 'empty';
			if (button.dataset.confirm) {
				const row = button.closest('[data-quarantine-row]');
				const name = row && row.querySelector('.item-name');
				const listed = action === 'empty'
					? [...quarantine.querySelectorAll('[data-quarantine-row]')].map(item => (item.querySelector('.item-name') || item).textContent.trim())
					: (name ? [name.textContent.trim()] : []);
				if (!await confirmDialog({ title: button.dataset.confirm, list: listed, danger: action !== 'restore', confirmLabel: button.textContent.trim() || t('Delete') })) {
					return;
				}
			}
			const what = { restore: t('Could not put the file back'), delete: t('Could not delete the file'), empty: t('Could not empty the quarantine') }[action];
			const body = new URLSearchParams({ id: button.dataset.quarantineRestore || button.dataset.quarantineDelete || '' });
			setButtonBusy(button, true);
			fetch(`/quarantine/${action}`, { method: 'POST', body })
				.then(readBackupAnswer)
				.then(({ ok, json }) => {
					if (!ok) {
						setButtonBusy(button, false);
						backupFailed(what, json);
						return;
					}
					insertAlert(mainContainer(), 'alert-success', 'bi-check-circle-fill', '', json.message);
					const row = button.closest('[data-quarantine-row]');
					if (row && quarantine.querySelectorAll('[data-quarantine-row]').length > 1) {
						row.classList.add('quarantine-row-out');
						setTimeout(() => window.location.reload(), 450);
					} else {
						window.location.reload();
					}
				})
				.catch(() => {
					setButtonBusy(button, false);
					backupFailed(what);
				});
		});
	}

	// installable app; browsers only allow it on HTTPS or localhost
	if ('serviceWorker' in navigator && window.isSecureContext) {
		navigator.serviceWorker.register('/sw.js').catch(() => undefined);
	}

	// searches every missing cover again; the progress is shown in Tasks
	document.querySelectorAll('[data-covers-retry]').forEach(button => {
		button.addEventListener('click', () => {
			setButtonBusy(button, true);
			runAsTask(() => fetch('/covers/retry', { method: 'POST' })).then(response => {
				if (!response.ok) {
					setButtonBusy(button, false);
					showFailure(t('Could not search the covers again'), t('Unexpected server response (%v).', response.status), () => button.click());
				}
			}).catch(() => {
				setButtonBusy(button, false);
				showFailure(t('Could not search the covers again'), t('Could not reach the server.'), () => button.click());
			});
		});
	});

	initMarks();
	initWhatsNew();
	initSelfUpdate();
	initGamepad();
	initSounds();
	initCouchMode();
	initRevealOnScroll();
	initCollapsibleText();

	// selects and radio buttons that apply their form at once. With the keyboard the arrows of a
	// list only choose (each one would load the page again and leave the focus nowhere): Enter
	// or leaving the list applies the choice. The control has the focus again once the page is
	// loaded again.
	const REFOCUS_KEY = 'slm-refocus';
	try {
		const id = sessionStorage.getItem(REFOCUS_KEY);
		sessionStorage.removeItem(REFOCUS_KEY);
		const control = id && document.getElementById(id);
		if (control) {
			control.focus({ preventScroll: true });
		}
	} catch (e) {
		// not kept: the focus starts at the top
	}
	const apply = input => {
		if (!input.form) {
			return;
		}
		try {
			if (input.id) {
				sessionStorage.setItem(REFOCUS_KEY, input.id);
			}
		} catch (e) {
			// the focus is not given back
		}
		input.form.submit();
	};
	document.querySelectorAll('[data-autosubmit]').forEach(input => {
		if (input.tagName !== 'SELECT') {
			input.addEventListener('change', () => apply(input));
			return;
		}
		let byKeyboard = false;
		let chosen = input.value;
		input.addEventListener('keydown', e => {
			byKeyboard = true;
			if (e.key === 'Enter' && input.value !== chosen) {
				e.preventDefault();
				apply(input);
			}
		});
		input.addEventListener('pointerdown', () => {
			byKeyboard = false;
		});
		input.addEventListener('change', () => {
			if (!byKeyboard) {
				apply(input);
			}
		});
		input.addEventListener('blur', () => {
			if (byKeyboard && input.value !== chosen) {
				apply(input);
			}
			chosen = input.value;
		});
	});

	// the explanation of a notice opens below its line
	document.querySelectorAll('[data-notice-toggle]').forEach(button => {
		button.addEventListener('click', () => {
			const open = button.getAttribute('aria-expanded') !== 'true';
			button.setAttribute('aria-expanded', String(open));
			button.closest('.notice').classList.toggle('is-open', open);
		});
	});

	// notices that stay closed once closed (for a week, so they are not forgotten for good)
	document.querySelectorAll('[data-remember-close]').forEach(notice => {
		const key = notice.dataset.rememberClose;
		let closed = 0;
		try {
			closed = Number(localStorage.getItem(key) || 0);
		} catch (e) {
			// not remembered
		}
		if (Date.now() - closed > 7 * 24 * 3600 * 1000) {
			notice.hidden = false;
		} else {
			notice.hidden = true;
		}
		notice.addEventListener('closed.bs.alert', () => {
			try {
				localStorage.setItem(key, String(Date.now()));
			} catch (e) {
				// not remembered
			}
		});
	});

	// the notice of a new version, with its star on GitHub, shows on every page while there is
	// one: closing it hides it on this page only
	const updateNotice = document.querySelector('[data-update-version]');
	if (updateNotice) {
		updateNotice.hidden = false;
		try {
			localStorage.removeItem('slm-update-dismissed');
		} catch (e) {
			// nothing kept
		}
	}

	document.querySelectorAll('[data-verify]').forEach(button => {
		button.addEventListener('click', () => {
			setButtonBusy(button, true);
			const body = new URLSearchParams({ all: button.dataset.verify === 'all' ? 'true' : 'false', scope: button.dataset.verify });
			// the level chosen on the page; without a choice, both
			const level = document.querySelector('input[name="verify_level"]:checked');
			if (level) {
				body.set('level', level.value);
			}
			runAsTask(() => fetch('/verify/start', { method: 'POST', body })).then(response => {
				if (response.ok) {
					return response.json().catch(() => ({})).then(json => {
						if (json && json.queued) {
							setButtonBusy(button, false);
							insertQueuedNote(mainContainer(), json.queued);
						}
						if (json && json.nothing) {
							setButtonBusy(button, false);
							insertAlert(mainContainer(), 'alert-info', 'bi-check-circle-fill', t('Nothing to check'), t('No file is new or changed since the last check.'));
						}
					});
				}
				return response.json().catch(() => ({})).then(json => {
					setButtonBusy(button, false);
					const error = json.globalError || {};
					showFailure(error.strongMessage || t('Could not start the check'), error.message || t('Unexpected server response (%v).', response.status));
				});
			}).catch(() => {
				setButtonBusy(button, false);
				showFailure(t('Could not start the check'), t('Could not reach the server.'), () => button.click());
			});
		});
	});
	initCountUp();
	initDrawnChecks();
	initSlideRows();
	initFilterChips();
	initCoverLoading();
	initPauseOffscreen();
	initCardTilt();
	initSettingsSections();
	initCoverTransition();
	initQuickSearch();
	initTaskIndicator();
	initQueue();
	initYearReview();
	initCatalogue();
	initJukebox();
	initAutomationSettings();
	initWizard();
	initRegionRemove();
	initRegionMain();
	initMaintenance();
	initHistoryCharts();
	initIssueDelete();
	initIssueKeep();
	initEmptyFolders();
	initIssueIgnore();
	initCloseApp();
	initTitleRename();
	initTitleDelete();
	showWaitingToast();
	initUpdateKeep();
	initDLCKeep();
	initPlay();
	initSmartCollections();
	initActivityFilter();
	initIssueDeleteFile();
	initNonGameChoose();
	initGameUpload();
	initSearchClear();
	initCopyButtons();
	initOriginPaths();
	initFullRows();
	initScreenshots();
	initSpacePreparing();
	initPack();
	initOptimize();
	initEmuPack();
	initNupFix();
	initMeasure();
	initHeroMenus();
	initVaultSettings();
	initMobileApp();
	initOtherDevices();
	initSaveDelete();

	// forms that delete something ask first
	document.querySelectorAll('form[data-confirm]').forEach(form => {
		form.addEventListener('submit', e => {
			if (form.dataset.confirmed) {
				return;
			}
			e.preventDefault();
			const button = e.submitter || form.querySelector('[type="submit"]');
			confirmDialog({ title: form.dataset.confirm, danger: true, confirmLabel: button ? button.textContent.trim() : '' }).then(yes => {
				if (yes) {
					form.dataset.confirmed = 'true';
					setButtonBusy(button, true);
					form.submit();
				}
			});
		});
	});
	initNotificationTest();
	initThemeSwitcher();
	initBulkActions();
}, false);
