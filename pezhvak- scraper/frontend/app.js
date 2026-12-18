(() => {
  'use strict';

  const getAppAPI = () => window.go && window.go.main && window.go.main.App;
  const getRuntimeAPI = () => window.runtime;

  const state = {
    activeTab: 'unpack',
    config: null,
    queue: [], // [{ sourcePath, outputName, defaultSlug, label, sizeBytes }]
    projects: [],
    projectSearch: '',
    scriptMode: 'static', // 'static' | 'extract'
    isBuilding: false,
    lastResult: null,
  };

  // Cached DOM references
  const el = {
    tabButtons: document.querySelectorAll('.seg-btn'),
    panelUnpack: document.getElementById('panel-unpack'),
    panelProjects: document.getElementById('panel-projects'),
    projectsCountBadge: document.getElementById('projects-count-badge'),

    dropzone: document.getElementById('dropzone'),
    btnBrowseFiles: document.getElementById('btn-browse-files'),

    queueCard: document.getElementById('queue-card'),
    queueMetaPill: document.getElementById('queue-meta-pill'),
    queueList: document.getElementById('queue-list'),
    btnAddMore: document.getElementById('btn-add-more'),
    btnClearQueue: document.getElementById('btn-clear-queue'),

    inputProjectName: document.getElementById('input-project-name'),
    inputOutputDir: document.getElementById('input-output-dir'),
    btnSelectFolder: document.getElementById('btn-select-folder'),

    btnToggleOptions: document.getElementById('btn-toggle-options'),
    optionsBody: document.getElementById('options-body'),
    optionsSummary: document.getElementById('options-summary'),
    optFormat: document.getElementById('opt-format'),
    optExtractCSS: document.getElementById('opt-extract-css'),
    optSkipMedia: document.getElementById('opt-skip-media'),
    optCleanupHTML: document.getElementById('opt-cleanup-html'),
    optDedup: document.getElementById('opt-dedup'),
    optMaxSize: document.getElementById('opt-max-size'),
    scriptModeBtns: document.querySelectorAll('.mini-seg-btn'),

    targetPathPreview: document.getElementById('target-path-preview'),
    btnBuild: document.getElementById('btn-build'),
    btnCancelBuild: document.getElementById('btn-cancel-build'),

    progressCard: document.getElementById('progress-card'),
    progressStagePill: document.getElementById('progress-stage-pill'),
    progressMessage: document.getElementById('progress-message'),
    progressPercent: document.getElementById('progress-percent'),
    progressFill: document.getElementById('progress-fill'),
    progressPageInfo: document.getElementById('progress-page-info'),
    progressAssetsInfo: document.getElementById('progress-assets-info'),

    errorBanner: document.getElementById('build-error-banner'),
    errorText: document.getElementById('build-error-text'),

    resultCard: document.getElementById('result-card'),
    resultProjectName: document.getElementById('result-project-name'),
    resultOutputPath: document.getElementById('result-output-path'),
    resultDuration: document.getElementById('result-duration'),
    statSizeFlow: document.getElementById('stat-size-flow'),
    statSavedPct: document.getElementById('stat-saved-pct'),
    statFonts: document.getElementById('stat-fonts'),
    statImages: document.getElementById('stat-images'),
    statIcons: document.getElementById('stat-icons'),
    statCSS: document.getElementById('stat-css'),
    statDedup: document.getElementById('stat-dedup'),
    btnResultPreview: document.getElementById('btn-result-preview'),
    btnResultFolder: document.getElementById('btn-result-folder'),
    btnResultIndex: document.getElementById('btn-result-index'),
    btnResultVSCode: document.getElementById('btn-result-vscode'),

    skippedDrawer: document.getElementById('skipped-drawer'),
    btnToggleSkipped: document.getElementById('btn-toggle-skipped'),
    skippedCountBadge: document.getElementById('skipped-count-badge'),
    skippedBody: document.getElementById('skipped-body'),
    skippedList: document.getElementById('skipped-list'),

    inputProjectSearch: document.getElementById('input-project-search'),
    btnRefreshProjects: document.getElementById('btn-refresh-projects'),
    projectsGrid: document.getElementById('projects-grid'),
    projectsEmpty: document.getElementById('projects-empty'),
    btnGoUnpack: document.getElementById('btn-go-unpack'),

    toastHost: document.getElementById('toast-host'),
  };

  async function init() {
    bindUIEvents();
    bindWailsEvents();
    await loadConfig();
    await loadProjects();
    updateTargetPathPreview();
    updateOptionsSummary();
    updateBuildButtonState();
  }

  function bindUIEvents() {
    // Tabs
    el.tabButtons.forEach((btn) => {
      btn.addEventListener('click', () => switchTab(btn.dataset.tab));
    });

    el.btnGoUnpack.addEventListener('click', () => switchTab('unpack'));

    // File Dropzone click / keyboard
    el.dropzone.addEventListener('click', (e) => {
      if (e.target.closest('#btn-browse-files')) return;
      handleSelectFiles();
    });
    el.dropzone.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' || e.key === ' ') {
        e.preventDefault();
        handleSelectFiles();
      }
    });
    el.btnBrowseFiles.addEventListener('click', (e) => {
      e.stopPropagation();
      handleSelectFiles();
    });
    el.btnAddMore.addEventListener('click', handleSelectFiles);
    el.btnClearQueue.addEventListener('click', () => {
      state.queue = [];
      renderQueue();
      updateBuildButtonState();
      updateTargetPathPreview();
    });

    // Visual drag hover fallback
    el.dropzone.addEventListener('dragover', (e) => {
      e.preventDefault();
      el.dropzone.classList.add('is-dragover');
    });
    el.dropzone.addEventListener('dragleave', () => {
      el.dropzone.classList.remove('is-dragover');
    });
    el.dropzone.addEventListener('drop', (e) => {
      e.preventDefault();
      el.dropzone.classList.remove('is-dragover');
    });

    // Config inputs
    el.inputProjectName.addEventListener('input', () => {
      updateTargetPathPreview();
      updateBuildButtonState();
    });

    el.btnSelectFolder.addEventListener('click', handleSelectOutputFolder);

    // Collapsible Build Options Drawer
    el.btnToggleOptions.addEventListener('click', () => {
      const expanded = el.btnToggleOptions.getAttribute('aria-expanded') === 'true';
      el.btnToggleOptions.setAttribute('aria-expanded', String(!expanded));
      el.optionsBody.classList.toggle('is-hidden', expanded);
    });

    // Collapsible Skipped Assets Drawer
    el.btnToggleSkipped.addEventListener('click', () => {
      const expanded = el.btnToggleSkipped.getAttribute('aria-expanded') === 'true';
      el.btnToggleSkipped.setAttribute('aria-expanded', String(!expanded));
      el.skippedBody.classList.toggle('is-hidden', expanded);
    });

    // Option controls update summary
    [
      el.optFormat,
      el.optExtractCSS,
      el.optSkipMedia,
      el.optCleanupHTML,
      el.optDedup,
      el.optMaxSize,
    ].forEach((input) => {
      input.addEventListener('change', () => {
        updateOptionsSummary();
        persistConfigDebounced();
      });
    });

    el.scriptModeBtns.forEach((btn) => {
      btn.addEventListener('click', () => {
        state.scriptMode = btn.dataset.scriptMode;
        el.scriptModeBtns.forEach((b) => {
          b.classList.toggle('is-active', b.dataset.scriptMode === state.scriptMode);
        });
        updateOptionsSummary();
        persistConfigDebounced();
      });
    });

    // Build & Cancel
    el.btnBuild.addEventListener('click', handleStartBuild);
    el.btnCancelBuild.addEventListener('click', handleCancelBuild);

    // Result Quick Actions
    el.btnResultPreview.addEventListener('click', () => {
      if (state.lastResult) handleOpenPreview(state.lastResult.outputDir);
    });
    el.btnResultFolder.addEventListener('click', () => {
      if (state.lastResult) handleOpenFolder(state.lastResult.outputDir);
    });
    el.btnResultIndex.addEventListener('click', () => {
      if (state.lastResult) {
        const entry = resolveEntryPageFile(state.lastResult);
        handleOpenFile(joinOSPath(state.lastResult.outputDir, entry));
      }
    });
    el.btnResultVSCode.addEventListener('click', () => {
      if (state.lastResult) handleOpenVSCode(state.lastResult.outputDir);
    });

    // Projects Tab
    el.inputProjectSearch.addEventListener('input', () => {
      state.projectSearch = el.inputProjectSearch.value.trim().toLowerCase();
      renderProjects();
    });
    el.btnRefreshProjects.addEventListener('click', async () => {
      await loadProjects();
      showToast('Project list refreshed');
    });
  }

  function bindWailsEvents() {
    const rt = getRuntimeAPI();
    if (!rt || typeof rt.EventsOn !== 'function') return;

    rt.EventsOn('files:dropped', (items) => {
      el.dropzone.classList.remove('is-dragover');
      if (Array.isArray(items) && items.length > 0) {
        switchTab('unpack');
        addPagesToQueue(items);
        showToast(`Added ${items.length} HTML file${items.length > 1 ? 's' : ''}`);
      }
    });

    rt.EventsOn('build:progress', (ev) => {
      if (!ev) return;
      renderProgress(ev);
    });
  }

  function switchTab(tab) {
    state.activeTab = tab;
    el.tabButtons.forEach((btn) => {
      const active = btn.dataset.tab === tab;
      btn.classList.toggle('is-active', active);
      btn.setAttribute('aria-selected', String(active));
    });
    el.panelUnpack.classList.toggle('is-active', tab === 'unpack');
    el.panelProjects.classList.toggle('is-active', tab === 'projects');

    if (tab === 'projects') {
      loadProjects();
    }
  }

  async function loadConfig() {
    const api = getAppAPI();
    if (!api) return;
    try {
      const cfg = await api.GetConfig();
      state.config = cfg;
      if (cfg.outputRoot) {
        el.inputOutputDir.value = cfg.outputRoot;
      }
      if (cfg.defaultOptions) {
        applyOptionsToUI(cfg.defaultOptions);
      }
    } catch (err) {
      showToast(`Failed to load config: ${err}`, 'error');
    }
  }

  function applyOptionsToUI(opts) {
    el.optFormat.checked = Boolean(opts.formatHTML || opts.formatCSS);
    el.optExtractCSS.checked = opts.extractInlineCSS !== false;
    el.optSkipMedia.checked = opts.skipMedia !== false;
    el.optCleanupHTML.checked = opts.cleanupHTML !== false;
    el.optDedup.checked = opts.dedupAssets !== false;
    el.optMaxSize.value = typeof opts.maxAssetSizeMB === 'number' ? String(opts.maxAssetSizeMB) : '25';

    state.scriptMode = opts.extractScripts && !opts.stripScripts ? 'extract' : 'static';
    el.scriptModeBtns.forEach((b) => {
      b.classList.toggle('is-active', b.dataset.scriptMode === state.scriptMode);
    });
    updateOptionsSummary();
  }

  function collectBuildOptions() {
    const formatEnabled = el.optFormat.checked;
    const maxSize = Math.max(0, parseFloat(el.optMaxSize.value) || 0);
    const isStatic = state.scriptMode === 'static';

    return {
      skipMedia: el.optSkipMedia.checked,
      maxAssetSizeMB: maxSize,
      stripScripts: isStatic,
      extractScripts: !isStatic,
      extractInlineCSS: el.optExtractCSS.checked,
      cleanupHTML: el.optCleanupHTML.checked,
      formatHTML: formatEnabled,
      formatCSS: formatEnabled,
      dedupAssets: el.optDedup.checked,
    };
  }

  let saveTimer = null;
  function persistConfigDebounced() {
    clearTimeout(saveTimer);
    saveTimer = setTimeout(async () => {
      const api = getAppAPI();
      if (!api || !state.config) return;
      const updated = {
        ...state.config,
        outputRoot: el.inputOutputDir.value.trim() || state.config.outputRoot,
        defaultOptions: collectBuildOptions(),
      };
      state.config = updated;
      try {
        await api.SaveConfig(updated);
      } catch (_) {
        // Non-blocking background persistence
      }
    }, 300);
  }

  function updateOptionsSummary() {
    const parts = [];
    if (el.optFormat.checked) parts.push('Pretty HTML/CSS');
    parts.push(state.scriptMode === 'static' ? 'Pure Static' : 'Extract JS');
    if (el.optSkipMedia.checked) parts.push('Skip Media');
    const maxMB = parseFloat(el.optMaxSize.value) || 0;
    if (maxMB > 0) parts.push(`≤${maxMB}MB`);
    el.optionsSummary.textContent = parts.join(' · ');
  }

  async function handleSelectFiles() {
    if (state.isBuilding) return;
    const api = getAppAPI();
    if (!api) return;
    try {
      const items = await api.SelectHTMLFiles();
      if (Array.isArray(items) && items.length > 0) {
        await addPagesToQueue(items);
      }
    } catch (err) {
      showToast(`Could not select files: ${err}`, 'error');
    }
  }

  async function addPagesToQueue(items) {
    const existingPaths = new Set(state.queue.map((q) => q.sourcePath.toLowerCase()));
    const existingSlugs = new Set(state.queue.map((q) => q.outputName.toLowerCase()));
    const newlyAddedPaths = [];

    for (const item of items) {
      if (!item || !item.sourcePath) continue;
      const key = item.sourcePath.toLowerCase();
      if (existingPaths.has(key)) continue;

      let outName = normalizeOutputSlug(item.outputName || 'page.html');
      const isFirstInQueue = state.queue.length === 0 && !existingSlugs.has('index.html');
      if (isFirstInQueue && existingSlugs.size === 0) {
        outName = 'index.html';
      } else if (existingSlugs.has(outName.toLowerCase())) {
        const base = outName.replace(/\.html?$/i, '');
        let n = 2;
        while (existingSlugs.has(`${base}-${n}.html`.toLowerCase())) n++;
        outName = `${base}-${n}.html`;
      }

      const defaultSlug = outName === 'index.html'
        ? normalizeOutputSlug(item.outputName && item.outputName !== 'index.html' ? item.outputName : deriveSlugFromPath(item.sourcePath))
        : outName;

      existingPaths.add(key);
      existingSlugs.add(outName.toLowerCase());
      newlyAddedPaths.push(item.sourcePath);

      state.queue.push({
        sourcePath: item.sourcePath,
        outputName: outName,
        defaultSlug,
        label: item.label || basename(item.sourcePath),
        sizeBytes: 0,
      });
    }

    // Auto-fill project name from first file if empty
    if (!el.inputProjectName.value.trim() && state.queue.length > 0) {
      el.inputProjectName.value = deriveProjectNameFromPath(state.queue[0].sourcePath);
    }

    // Fetch exact file sizes for queue summary
    const api = getAppAPI();
    if (api && typeof api.GetFileSizes === 'function' && newlyAddedPaths.length > 0) {
      try {
        const sizesMap = await api.GetFileSizes(newlyAddedPaths);
        for (const q of state.queue) {
          if (sizesMap && typeof sizesMap[q.sourcePath] === 'number') {
            q.sizeBytes = sizesMap[q.sourcePath];
          }
        }
      } catch (_) {
        // Fallback to label string display
      }
    }

    renderQueue();
    updateTargetPathPreview();
    updateBuildButtonState();
  }

  function renderQueue() {
    if (state.queue.length === 0) {
      el.queueCard.classList.add('is-hidden');
      el.queueList.innerHTML = '';
      return;
    }

    el.queueCard.classList.remove('is-hidden');
    const totalBytes = state.queue.reduce((acc, q) => acc + (q.sizeBytes || 0), 0);
    const totalText = totalBytes > 0 ? ` · ${formatBytes(totalBytes)}` : '';
    el.queueMetaPill.textContent = `${state.queue.length} ${state.queue.length === 1 ? 'file' : 'files'}${totalText}`;

    el.queueList.innerHTML = '';
    state.queue.forEach((item, index) => {
      const isPrimary = item.outputName.toLowerCase() === 'index.html';
      const origName = basename(item.sourcePath);
      const sizeText = item.sizeBytes > 0 ? formatBytes(item.sizeBytes) : extractSizeFromLabel(item.label);

      const row = document.createElement('div');
      row.className = `queue-row${isPrimary ? ' is-primary' : ''}`;
      row.innerHTML = `
        <div class="queue-source" title="${escapeHTML(item.sourcePath)}">
          <div class="queue-file-icon" aria-hidden="true">
            <svg class="icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round">
              <path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"/>
              <polyline points="14 2 14 8 20 8"/>
            </svg>
          </div>
          <div class="queue-source-meta">
            <span class="queue-orig-name" dir="auto">${escapeHTML(origName)}</span>
            <span class="queue-size mono">${escapeHTML(sizeText)}</span>
          </div>
        </div>
        <div class="queue-slug-wrap">
          <span class="queue-arrow" aria-hidden="true">→</span>
          <input
            type="text"
            class="queue-slug-input"
            value="${escapeHTML(item.outputName)}"
            aria-label="Output filename for ${escapeHTML(origName)}"
            spellcheck="false"
          >
        </div>
        <button
          type="button"
          class="primary-pill-btn${isPrimary ? ' is-active' : ''}"
          title="Set as primary index.html"
        >
          <span>${isPrimary ? 'Primary (index.html)' : 'Set Primary'}</span>
        </button>
        <button
          type="button"
          class="remove-btn"
          title="Remove from queue"
          aria-label="Remove ${escapeHTML(origName)}"
        >
          <svg class="icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round">
            <line x1="18" y1="6" x2="6" y2="18"/>
            <line x1="6" y1="6" x2="18" y2="18"/>
          </svg>
        </button>
      `;

      const slugInput = row.querySelector('.queue-slug-input');
      slugInput.addEventListener('change', () => {
        const clean = normalizeOutputSlug(slugInput.value);
        state.queue[index].outputName = clean;
        if (clean.toLowerCase() !== 'index.html') {
          state.queue[index].defaultSlug = clean;
        }
        renderQueue();
      });

      const primaryBtn = row.querySelector('.primary-pill-btn');
      primaryBtn.addEventListener('click', () => setPrimaryPage(index));

      const removeBtn = row.querySelector('.remove-btn');
      removeBtn.addEventListener('click', () => {
        state.queue.splice(index, 1);
        renderQueue();
        updateBuildButtonState();
        updateTargetPathPreview();
      });

      el.queueList.appendChild(row);
    });
  }

  function setPrimaryPage(targetIndex) {
    const used = new Set();
    state.queue.forEach((item, idx) => {
      if (idx !== targetIndex && item.outputName.toLowerCase() !== 'index.html') {
        used.add(item.outputName.toLowerCase());
      }
    });

    state.queue.forEach((item, idx) => {
      if (idx === targetIndex) {
        item.outputName = 'index.html';
        return;
      }
      if (item.outputName.toLowerCase() === 'index.html') {
        let fallback = item.defaultSlug && item.defaultSlug.toLowerCase() !== 'index.html'
          ? item.defaultSlug
          : `page-${idx + 1}.html`;
        if (used.has(fallback.toLowerCase())) {
          const base = fallback.replace(/\.html?$/i, '');
          let n = 2;
          while (used.has(`${base}-${n}.html`.toLowerCase())) n++;
          fallback = `${base}-${n}.html`;
        }
        item.outputName = fallback;
        used.add(fallback.toLowerCase());
      }
    });

    renderQueue();
  }

  async function handleSelectOutputFolder() {
    if (state.isBuilding) return;
    const api = getAppAPI();
    if (!api) return;
    try {
      const folder = await api.SelectOutputFolder();
      if (folder) {
        el.inputOutputDir.value = folder;
        updateTargetPathPreview();
        persistConfigDebounced();
      }
    } catch (err) {
      showToast(`Folder selection failed: ${err}`, 'error');
    }
  }

  function updateTargetPathPreview() {
    const root = el.inputOutputDir.value.trim() || (state.config && state.config.outputRoot) || '';
    const name = el.inputProjectName.value.trim();
    if (!root) {
      el.targetPathPreview.textContent = name || '—';
      return;
    }
    el.targetPathPreview.textContent = name ? joinOSPath(root, name) : root;
  }

  function updateBuildButtonState() {
    el.btnBuild.disabled = state.isBuilding || state.queue.length === 0;
  }

  async function handleStartBuild() {
    if (state.isBuilding || state.queue.length === 0) return;
    const api = getAppAPI();
    if (!api) return;

    state.isBuilding = true;
    state.lastResult = null;
    updateBuildButtonState();
    el.btnCancelBuild.classList.remove('is-hidden');
    el.errorBanner.classList.add('is-hidden');
    el.resultCard.classList.add('is-hidden');
    el.progressCard.classList.remove('is-hidden');

    renderProgress({
      stage: 'init',
      percent: 0,
      currentPage: '',
      pageIndex: 0,
      totalPages: state.queue.length,
      message: 'Starting unpacking pipeline...',
      assetsCount: 0,
    });

    const projectName = el.inputProjectName.value.trim();
    const outputDir = el.inputOutputDir.value.trim();
    const opts = collectBuildOptions();
    const pagesPayload = state.queue.map((item) => ({
      sourcePath: item.sourcePath,
      outputName: normalizeOutputSlug(item.outputName),
      label: item.label,
    }));

    try {
      const result = await api.StartBuild(projectName, outputDir, pagesPayload, opts);
      state.lastResult = result;
      el.progressCard.classList.add('is-hidden');
      renderBuildResult(result);
      await loadProjects();
      showToast(`Unpacked "${result.projectName}" cleanly`, 'success');
    } catch (err) {
      el.progressCard.classList.add('is-hidden');
      const msg = typeof err === 'string' ? err : (err && err.message) || 'Unknown build error';
      el.errorText.textContent = msg;
      el.errorBanner.classList.remove('is-hidden');
      showToast('Build stopped', 'error');
    } finally {
      state.isBuilding = false;
      el.btnCancelBuild.classList.add('is-hidden');
      updateBuildButtonState();
    }
  }

  async function handleCancelBuild() {
    const api = getAppAPI();
    if (!api || typeof api.CancelBuild !== 'function') return;
    try {
      await api.CancelBuild();
      showToast('Cancelling build...');
    } catch (_) {
      // Ignore cancellation race
    }
  }

  function renderProgress(ev) {
    const pct = Math.min(100, Math.max(0, Number(ev.percent) || 0));
    el.progressStagePill.textContent = formatStageName(ev.stage);
    el.progressMessage.textContent = ev.message || 'Processing...';
    el.progressPercent.textContent = `${Math.round(pct)}%`;
    el.progressFill.style.width = `${pct}%`;

    if (ev.currentPage) {
      el.progressPageInfo.textContent = ev.totalPages > 0
        ? `${ev.currentPage} (${ev.pageIndex}/${ev.totalPages})`
        : ev.currentPage;
    } else {
      el.progressPageInfo.textContent = ev.totalPages > 0
        ? `${ev.totalPages} page${ev.totalPages === 1 ? '' : 's'}`
        : '—';
    }

    const count = Number(ev.assetsCount) || 0;
    el.progressAssetsInfo.textContent = `${count} unique asset${count === 1 ? '' : 's'}`;
  }

  function renderBuildResult(res) {
    el.resultCard.classList.remove('is-hidden');
    el.resultProjectName.textContent = res.projectName || 'Project Ready';
    el.resultOutputPath.textContent = res.outputDir || '';
    el.resultDuration.textContent = `${((res.durationMs || 0) / 1000).toFixed(2)}s`;

    const inputBytes = Number(res.inputSizeBytes) || 0;
    const outputBytes = Number(res.outputSizeBytes) || 0;
    const savedPct = inputBytes > 0 ? ((1 - outputBytes / inputBytes) * 100) : 0;

    el.statSizeFlow.textContent = `${formatBytes(inputBytes)} → ${formatBytes(outputBytes)}`;
    el.statSavedPct.textContent = `${savedPct >= 0 ? '-' : '+'}${Math.abs(savedPct).toFixed(1)}%`;

    const s = res.summary || {};
    el.statFonts.textContent = String(s.fontCount || 0);
    el.statImages.textContent = String(s.imageCount || 0);
    el.statIcons.textContent = String(s.iconCount || 0);
    el.statCSS.textContent = String(s.cssCount || 0);
    el.statDedup.textContent = String(s.deduplicatedCount || 0);
    el.statDedup.title = s.savedByDedupBytes > 0
      ? `Saved ${formatBytes(s.savedByDedupBytes)} via SHA-256 deduplication`
      : 'Deduplicated shared assets';

    const entryFile = resolveEntryPageFile(res);
    const indexBtnLabel = el.btnResultIndex.querySelector('span');
    if (indexBtnLabel) {
      indexBtnLabel.textContent = `Open ${entryFile}`;
    }

    // Skipped assets / warnings drawer
    const skipped = Array.isArray(res.skipped) ? res.skipped : [];
    if (skipped.length > 0) {
      el.skippedDrawer.classList.remove('is-hidden');
      el.skippedCountBadge.textContent = String(skipped.length);
      el.btnToggleSkipped.setAttribute('aria-expanded', 'false');
      el.skippedBody.classList.add('is-hidden');

      el.skippedList.innerHTML = skipped.map((item) => `
        <div class="skipped-item">
          <span class="skipped-reason">${escapeHTML(formatSkipReason(item.reason))}</span>
          <span class="skipped-detail" title="${escapeHTML(item.source || '')}">
            ${escapeHTML(item.page || '')} · ${escapeHTML(item.source || '')}
          </span>
          <span class="skipped-meta">${escapeHTML(item.mimeType || 'unknown')}</span>
          <span class="skipped-meta">${escapeHTML(formatBytes(item.sizeBytes || 0))}</span>
        </div>
      `).join('');
    } else {
      el.skippedDrawer.classList.add('is-hidden');
      el.skippedList.innerHTML = '';
    }
  }

  async function loadProjects() {
    const api = getAppAPI();
    if (!api) return;
    try {
      const list = await api.GetProjects();
      state.projects = Array.isArray(list) ? list : [];
      el.projectsCountBadge.textContent = String(state.projects.length);
      renderProjects();
    } catch (err) {
      showToast(`Failed to load projects: ${err}`, 'error');
    }
  }

  function renderProjects() {
    const query = state.projectSearch;
    const filtered = state.projects.filter((p) => {
      if (!query) return true;
      return (p.name || '').toLowerCase().includes(query) ||
        (p.outputDir || '').toLowerCase().includes(query);
    });

    if (filtered.length === 0) {
      el.projectsGrid.innerHTML = '';
      el.projectsEmpty.classList.remove('is-hidden');
      return;
    }

    el.projectsEmpty.classList.add('is-hidden');
    el.projectsGrid.innerHTML = '';

    filtered.forEach((proj) => {
      const inputBytes = Number(proj.inputSizeBytes) || 0;
      const outputBytes = Number(proj.outputSizeBytes) || 0;
      const savedPct = inputBytes > 0 ? ((1 - outputBytes / inputBytes) * 100) : 0;
      const a = proj.assets || {};

      const card = document.createElement('article');
      card.className = 'project-card';
      card.innerHTML = `
        <div class="project-card-top">
          <div>
            <h3 class="project-name" dir="auto">${escapeHTML(proj.name || 'Untitled Project')}</h3>
            <div class="project-date">${escapeHTML(formatDate(proj.createdAt))}</div>
          </div>
          <span class="meta-pill mono">${proj.pageCount || 1} ${(proj.pageCount || 1) === 1 ? 'page' : 'pages'}</span>
        </div>

        <div class="project-metrics">
          <div class="project-size-col">
            <span class="project-size-main mono">${escapeHTML(formatBytes(outputBytes))}</span>
            <span class="project-size-sub mono">from ${escapeHTML(formatBytes(inputBytes))}</span>
          </div>
          <span class="badge badge-sage mono">${savedPct >= 0 ? '-' : '+'}${Math.abs(savedPct).toFixed(0)}%</span>
        </div>

        <div class="project-assets-strip">
          <span class="micro-pill">${a.fontCount || 0} fonts</span>
          <span class="micro-pill">${a.imageCount || 0} imgs</span>
          <span class="micro-pill">${a.iconCount || 0} icons</span>
          <span class="micro-pill">${a.cssCount || 0} css</span>
        </div>

        <div class="project-path mono" title="${escapeHTML(proj.outputDir || '')}">${escapeHTML(proj.outputDir || '')}</div>

        <div class="project-card-actions">
          <div class="project-action-group">
            <button type="button" class="card-action-btn is-primary-action" data-action="preview" title="Start local preview server">
              <svg class="icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round">
                <circle cx="12" cy="12" r="10"/>
                <line x1="2" y1="12" x2="22" y2="12"/>
                <path d="M12 2a15.3 15.3 0 0 1 4 10 15.3 15.3 0 0 1-4 10 15.3 15.3 0 0 1-4-10 15.3 15.3 0 0 1 4-10z"/>
              </svg>
              <span>Preview</span>
            </button>
            <button type="button" class="card-action-btn" data-action="folder" title="Open project folder">
              <svg class="icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round">
                <path d="M22 19a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h5l2 3h9a2 2 0 0 1 2 2z"/>
              </svg>
              <span>Folder</span>
            </button>
            <button type="button" class="card-action-btn" data-action="vscode" title="Open in VS Code">
              <svg class="icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round">
                <polyline points="16 18 22 12 16 6"/>
                <polyline points="8 6 2 12 8 18"/>
              </svg>
              <span>Code</span>
            </button>
          </div>
          <button type="button" class="card-action-btn is-danger" data-action="delete" title="Remove from history (files remain on disk)" aria-label="Remove project from history">
            <svg class="icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round">
              <polyline points="3 6 5 6 21 6"/>
              <path d="M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6"/>
              <path d="M10 11v6"/>
              <path d="M14 11v6"/>
            </svg>
          </button>
        </div>
      `;

      card.querySelector('[data-action="preview"]').addEventListener('click', () => handleOpenPreview(proj.outputDir));
      card.querySelector('[data-action="folder"]').addEventListener('click', () => handleOpenFolder(proj.outputDir));
      card.querySelector('[data-action="vscode"]').addEventListener('click', () => handleOpenVSCode(proj.outputDir));
      card.querySelector('[data-action="delete"]').addEventListener('click', () => handleDeleteProject(proj.id, proj.name));

      el.projectsGrid.appendChild(card);
    });
  }

  async function handleOpenPreview(projectDir) {
    const api = getAppAPI();
    if (!api) return;
    try {
      const url = await api.StartPreview(projectDir);
      showToast(`Preview running at ${url}`, 'success');
    } catch (err) {
      showToast(`Preview error: ${err}`, 'error');
    }
  }

  async function handleOpenFolder(dirPath) {
    const api = getAppAPI();
    if (!api) return;
    try {
      await api.OpenFolder(dirPath);
    } catch (err) {
      showToast(`Could not open folder: ${err}`, 'error');
    }
  }

  async function handleOpenFile(filePath) {
    const api = getAppAPI();
    if (!api) return;
    try {
      await api.OpenFile(filePath);
    } catch (err) {
      showToast(`Could not open file: ${err}`, 'error');
    }
  }

  async function handleOpenVSCode(projectDir) {
    const api = getAppAPI();
    if (!api) return;
    try {
      await api.OpenInVSCode(projectDir);
    } catch (err) {
      showToast(`${err}`, 'error');
    }
  }

  async function handleDeleteProject(id, name) {
    const api = getAppAPI();
    if (!api) return;
    try {
      await api.DeleteProjectRecord(id);
      await loadProjects();
      showToast(`Removed "${name}" from history`);
    } catch (err) {
      showToast(`Remove failed: ${err}`, 'error');
    }
  }

  // Helpers
  function resolveEntryPageFile(res) {
    const pages = Array.isArray(res.pages) ? res.pages : [];
    const indexEntry = pages.find((p) => (p.outputFile || '').toLowerCase() === 'index.html');
    if (indexEntry) return indexEntry.outputFile;
    if (pages.length > 0 && pages[0].outputFile) return pages[0].outputFile;
    return 'index.html';
  }

  function joinOSPath(base, leaf) {
    if (!base) return leaf;
    const sep = base.includes('\\') ? '\\' : '/';
    return base.replace(/[\\/]+$/, '') + sep + leaf.replace(/^[\\/]+/, '');
  }

  function basename(p) {
    if (!p) return '';
    const parts = p.split(/[\\/]/);
    return parts[parts.length - 1] || p;
  }

  function normalizeOutputSlug(raw) {
    const trimmed = String(raw || '').trim().replace(/[<>:"/\\|?*]+/g, '-');
    if (!trimmed) return 'page.html';
    if (/\.html?$/i.test(trimmed)) return trimmed;
    return `${trimmed}.html`;
  }

  function deriveSlugFromPath(p) {
    const name = basename(p).replace(/\.html?$/i, '');
    const clean = name.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 32);
    return clean ? `${clean}.html` : 'page.html';
  }

  function deriveProjectNameFromPath(p) {
    const name = basename(p)
      .replace(/\.html?$/i, '')
      .replace(/\s*\([^)]*[_:][^)]*\)\s*$/, '')
      .trim();
    return name.slice(0, 40) || 'unpacked-project';
  }

  function extractSizeFromLabel(label) {
    const match = String(label || '').match(/\(([^)]+)\)\s*$/);
    return match ? match[1] : 'HTML';
  }

  function formatBytes(bytes) {
    const n = Number(bytes) || 0;
    if (n >= 1024 * 1024 * 1024) return `${(n / (1024 * 1024 * 1024)).toFixed(2)} GB`;
    if (n >= 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)} MB`;
    if (n >= 1024) return `${(n / 1024).toFixed(1)} KB`;
    return `${n} B`;
  }

  function formatStageName(stage) {
    const map = {
      init: 'Initializing',
      read: 'Reading',
      unpacking: 'Unpacking',
      formatting: 'Formatting',
      manifest: 'Writing',
      done: 'Completed',
      cancelled: 'Cancelled',
      error: 'Error',
    };
    return map[stage] || stage || 'Working';
  }

  function formatSkipReason(reason) {
    const map = {
      media_skipped: 'Media Skipped',
      exceeds_max_size: 'Exceeds Limit',
      invalid_data_uri: 'Invalid Data URI',
    };
    return map[reason] || reason || 'Skipped';
  }

  function formatDate(iso) {
    if (!iso) return '';
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return '';
    return d.toLocaleDateString(undefined, {
      year: 'numeric',
      month: 'short',
      day: 'numeric',
    });
  }

  function escapeHTML(str) {
    return String(str || '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function showToast(message, tone = 'default') {
    const toast = document.createElement('div');
    toast.className = `toast${tone === 'error' ? ' toast-error' : tone === 'success' ? ' toast-success' : ''}`;
    toast.textContent = message;
    el.toastHost.appendChild(toast);
    setTimeout(() => {
      toast.style.opacity = '0';
      toast.style.transform = 'translateY(6px)';
      toast.style.transition = 'opacity 160ms ease, transform 160ms ease';
      setTimeout(() => toast.remove(), 180);
    }, 3200);
  }

  document.addEventListener('DOMContentLoaded', init);
})();