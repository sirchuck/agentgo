/* Computer Management Mode: browser controls only. All grants and mode state are server-owned. */
(function (global) {
  'use strict';
  const bridge = global.AgentGOCMMBridge;
  if (!bridge) return;
  const doc = global.document;
  const endpoint = '/api/work-mode/computer-management';
  const tooltip = 'Computer Management Mode (CMM) lets AgentGO request access to applications and files outside the project workspace on this computer. Actions remain subject to your approved permissions.';
  const scopeNames = { once: 'Once', session: 'This Work Session', always: 'Always in this project' };
  let state = null, identity = '', serial = 0, loading = false, saving = false;
  let view = '', review = null, modalGeneration = '', previousFocus = null;
  let filter = '', librarySignature = '', folderSignature = '';
  let folderReview = null, fileReview = null, selectedFolder = null, directory = '', documentFile = null;
  let uiEpoch = 0, fileSearch = '', editorOperation = 'write';
  let processRows = [], selectedProcess = null, preparedHost = null, hostState = null;
  let hostLoading = false, hostReadSerial = 0, processFilter = '', processSnapshotAt = '', selectedOperationId = '';
  let networkReview = null, networkSignature = '', commandNetwork = [];
  let activitySettings = null, activityPage = null, activityRequest = null, activityPages = [], activityCursor = '';
  let activityReadSerial = 0, activityLoading = false, activityExporting = false, activitySettingsReady = false, activityKind = 'activity';
  const el = id => doc.getElementById(id);
  const context = () => bridge.context();
  const key = value => JSON.stringify([value.project || '', value.lease || '']);
  const node = (tag, className, text) => {
    const result = doc.createElement(tag);
    if (className) result.className = className;
    if (text !== undefined) result.textContent = String(text);
    return result;
  };
  const button = (text, action, className = '') => {
    const result = node('button', 'cmm-button ' + className, text);
    result.type = 'button';
    result.addEventListener('click', action);
    return result;
  };
  function message(text, warning = false, returnToTerminal = false) {
    const target = el('cmmMessage');
    target.textContent = text || '';
    target.classList.toggle('is-error', warning);
    target.hidden = !text;
    el('cmmReturnTerminal').hidden = !returnToTerminal;
  }
  function continueHelp() { return context().cmmApprovalReady ? ' Return to Terminal, enter Continue, then press Continue.' : ''; }
  function toast(text, type = 'warning') { bridge.toast(String(text), type); }
  function close() {
    uiEpoch++;
    hostReadSerial++;
    activityReadSerial++;
    activitySettings = activityPage = activityRequest = networkReview = null;
    activityPages = []; activityCursor = ''; activityLoading = activityExporting = activitySettingsReady = false; commandNetwork = [];
    processRows = [];
    selectedProcess = preparedHost = hostState = null;
    hostLoading = false;
    processSnapshotAt = '';
    selectedOperationId = '';
    folderReview = fileReview = selectedFolder = documentFile = null;
    directory = '';
    for (const id of ['cmmPreviewContent', 'cmmEditorContent', 'cmmFileReviewContent', 'cmmEditorPath', 'cmmFilePath']) { if (el(id)) el(id).value = ''; }
    for (const id of ['cmmPreviewPath', 'cmmEditorRoot', 'cmmFileRoot']) { if (el(id)) el(id).textContent = ''; }
    for (const id of ['cmmProcessList', 'cmmProcessDetails', 'cmmHostReviewDetails', 'cmmCommandOutput', 'cmmActivityList', 'cmmDiagnosticList', 'cmmNetworkReviewDetails', 'cmmCommandNetworkList', 'cmmNetworkList', 'cmmNetworkPendingList']) { if (el(id)) el(id).replaceChildren(); }
    for (const id of ['cmmCommandStatus', 'cmmCommandStatusMeta', 'cmmCommandOutcome', 'cmmActiveCommandLabel']) { if (el(id)) el(id).textContent = ''; }
    if (el('cmmCommandResultSelect')) { el('cmmCommandResultSelect').replaceChildren(); delete el('cmmCommandResultSelect').dataset.options; }
    el('cmmCommandForm')?.reset();
    el('cmmNetworkForm')?.reset();
    for (const id of ['cmmActivitySearch', 'cmmActivityAction', 'cmmActivityResult', 'cmmDiagnosticSearch', 'cmmDiagnosticResult']) if (el(id)) el(id).value = '';
    if (el('cmmDetailedDiagnostics')) el('cmmDetailedDiagnostics').checked = false;
    for (const id of ['cmmActivityRetention', 'cmmActivityPage', 'cmmDiagnosticRetention', 'cmmDiagnosticPage', 'cmmDiagnosticMode', 'cmmNetworkReviewReason', 'cmmNetworkReviewExpires', 'cmmNetworkScopeHelp']) if (el(id)) el(id).textContent = '';
    if (el('cmmNetworkPendingSection')) el('cmmNetworkPendingSection').hidden = true;
    networkSignature = '';
    if (el('cmmForceAcknowledge')) el('cmmForceAcknowledge').checked = false;
    el('computerManagementModal').hidden = true;
    view = '';
    review = null;
    modalGeneration = '';
    message('');
    if (previousFocus?.isConnected) previousFocus.focus({ preventScroll: true });
    previousFocus = null;
  }
  function invalidate() {
    serial++;
    identity = key(context());
    state = null;
    loading = false;
    saving = false;
    close();
    render();
  }
  function ensureContext() {
    const current = context();
    if (identity !== key(current)) {
      identity = key(current);
      serial++;
      state = null;
      loading = false;
      saving = false;
      close();
    }
    return current;
  }
  function applyState(next, expected) {
    if (!next || next.project !== context().project || expected !== key(context())) return false;
    if (state?.generation && state.generation !== next.generation && view) close();
    state = next;
    // Opening a section can precede the first state fetch for this project.
    // Bind that already-open window to the freshly verified generation once.
    if (view && !modalGeneration) modalGeneration = next.generation || '';
    return true;
  }
  async function refresh({ silent = false } = {}) {
    const current = ensureContext();
    if (!current.project) { render(); return null; }
    if (saving) return state;
    const request = ++serial, expected = identity;
    loading = true;
    render();
    try {
      const result = await bridge.api(endpoint + '?project=' + encodeURIComponent(current.project));
      if (request !== serial || expected !== key(context())) return null;
      const previousError = state?.libraryError;
      if (!applyState(result.state || result, expected)) throw new Error('The active project changed. Open Computer Management again.');
      if (view === 'library') renderLibrary();
      if (view === 'folders') renderFolders();
      if (view === 'network') renderNetwork();
      if (view === 'files' || view === 'editor' || view === 'filePreview') renderFileAccess();
      if (['processes', 'process', 'hostReview', 'commandStatus', 'commandSettings'].includes(view)) renderHostAccess();
      if (state.libraryError) {
        if (view) message(state.libraryError, true);
        else if (!silent) toast(state.libraryError);
      } else if (previousError && view) message('');
      return state;
    } catch (error) {
      if (request === serial && !silent) {
        if (view) message(error.message || 'Could not load Computer Management permissions.', true);
        else toast(error.message || 'Could not load Computer Management permissions.');
      }
      if (!silent) throw error;
      return null;
    } finally {
      if (request === serial) loading = false;
      render();
    }
  }
  async function mutate(action, fields = {}, route = '') {
    const current = ensureContext();
    if (saving) throw new Error('Wait for the current permission change to finish.');
    if (!state?.generation || state.project !== current.project) throw new Error('Reload Computer Management before changing permissions.');
    const expected = identity, generation = state.generation, operation = ++serial;
    saving = true;
    loading = false;
    message('');
    render();
    try {
      const result = await bridge.api(endpoint + (route === true ? '/commands' : route ? '/' + route : ''), {
        method: 'POST', body: JSON.stringify({ project: current.project, generation, action, ...fields })
      });
      if (operation !== serial || expected !== key(context())) throw new Error('The session changed. This permission view has been closed.');
      if (result.state || (result.project && typeof result.enabled === 'boolean')) {
        if (!applyState(result.state || result, expected)) throw new Error('The project changed. Reload its permissions.');
      }
      return result;
    } catch (error) {
      if (operation === serial && expected === key(context()) && error.payload?.state) applyState(error.payload.state, expected);
      throw error;
    } finally {
      if (operation === serial) saving = false;
      render();
    }
  }
  function canChangeMode() {
    const current = ensureContext();
    return !!current.project && !current.busy && !state?.busy && !state?.libraryError && !loading && !saving;
  }
  function render() {
    const current = ensureContext();
    const toggle = el('computerManagementModeBtn');
    if (!toggle) return;
    const enabled = !!state?.enabled;
    toggle.classList.toggle('is-on', enabled);
    toggle.setAttribute('aria-pressed', String(enabled));
    toggle.setAttribute('aria-label', 'Computer Management Mode: ' + (enabled ? 'On' : 'Off'));
    toggle.title = tooltip;
    toggle.disabled = !current.project || !!current.busy || !!state?.busy || !!state?.libraryError || loading || saving;
    toggle.setAttribute('aria-busy', String(loading || saving));
    el('cmmCommandsBtn').disabled = !current.project;
    const acknowledge = el('cmmEnableBtn');
    acknowledge.disabled = !el('cmmAcknowledgment').checked || !canChangeMode();
    el('cmmNewCommandBtn').disabled = !canApprove();
    el('cmmRequestReviewBtn').disabled = !canApprove();
    el('cmmRefreshBtn').disabled = saving || loading;
    const blocked = saving || loading || !!current.busy || !!state?.busy || !state?.enabled || !!state?.libraryError;
    el('cmmNewFolderBtn').disabled = !canApprove();
    el('cmmFolderRequestBtn').disabled = !canApprove();
    el('cmmFoldersRefreshBtn').disabled = saving || loading;
    el('cmmActivityRefreshBtn').disabled = saving || loading;
    el('cmmFileRefreshBtn').disabled = blocked;
    el('cmmFileUpBtn').disabled = blocked || !directory;
    el('cmmFilePrepareBtn').disabled = blocked;
    const fileStillPending = !!fileReview && (state?.pendingFiles || []).some(item => item.id === fileReview.id);
    el('cmmFileApplyBtn').disabled = !canApprove() || !fileStillPending;
    if (view === 'fileReview' && fileReview && !fileStillPending && !saving) message('This file review has expired or was already answered. Return to Folders to prepare a new request.', true);
    el('cmmFileNewBtn').disabled = blocked || !currentFolder()?.write;
    el('cmmDirNewBtn').disabled = blocked || !currentFolder()?.write;
    el('cmmFileOpenBtn').disabled = blocked || !currentFolder()?.read;
    el('cmmEditCurrentBtn').disabled = blocked || !currentFolder()?.write || !documentFile || documentFile.lineEnding === 'mixed';
    el('cmmDeleteCurrentBtn').disabled = blocked || !currentFolder()?.write || !documentFile;
    el('computerManagementModal').querySelectorAll('[data-cmm-file-action]').forEach(btn => { btn.disabled = blocked; });
    el('computerManagementModal').querySelectorAll('[data-cmm-revoke]').forEach(btn => { btn.disabled = saving || loading; });
    el('computerManagementModal').querySelectorAll('[data-cmm-folder-approval]').forEach(btn => { btn.disabled = !canApprove() || !(state?.pendingFolders || []).some(item => item.id === folderReview?.id); });
    el('computerManagementModal').querySelectorAll('[data-cmm-approval]').forEach(btn => {
      btn.disabled = !canApprove() || !(state?.pending || []).some(item => item.id === review?.id);
    });
    if (view === 'review' && review && !(state?.pending || []).some(item => item.id === review.id) && !saving) message('This command review has expired or was already answered. Return to Commands to prepare a new request.', true);
    renderHostAccess();
    renderNetworkAccess();
    renderActivityAccess();
  }
  function showView(next) {
    ensureContext();
    if (!view) previousFocus = doc.activeElement;
    view = next;
    uiEpoch++;
    activityReadSerial++; activityLoading = activityExporting = false;
    modalGeneration = state?.generation || '';
    el('computerManagementModal').hidden = false;
    const titles = { acknowledge: 'Computer Management Mode', library: 'Approved Commands', program: 'Add an Exact Command · 1 of 3', arguments: 'Add an Exact Command · 2 of 3', commandNetwork: 'Add an Exact Command · 3 of 3', review: 'Review Command Permission', folders: 'Authorized Host Folders', folder: 'Add a Host Folder', folderReview: 'Review Folder Access', files: 'Host Files', editor: 'Prepare File Change', fileReview: 'Review File Change', filePreview: 'View Host File', activity: 'Recent Activity', processes: 'Host Applications & Processes', process: 'Review Host Process', hostReview: 'Review Host Action', commandStatus: 'Command Progress', commandSettings: 'Host Command Timeout', network: 'Network Permissions', networkRequest: 'Request a Network Endpoint', networkReview: 'Review Network Permission', activitySettings: 'Activity Settings · 1 of 2', diagnosticSettings: 'Activity Settings · 2 of 2', diagnostics: 'Detailed Diagnostics' };
    el('cmmTitle').textContent = titles[next];
    el('cmmProject').textContent = 'Project: ' + context().project;
    const tab = ['folders', 'folder', 'folderReview', 'files', 'editor', 'filePreview', 'fileReview'].includes(next) ? 'folders' : ['activity', 'diagnostics', 'activitySettings', 'diagnosticSettings'].includes(next) ? 'activity' : ['network', 'networkRequest', 'networkReview'].includes(next) ? 'network' : ['processes', 'process'].includes(next) ? 'processes' : 'library';
    el('cmmTabs').hidden = !['library', 'folders', 'activity', 'diagnostics', 'network', 'processes', 'commandStatus'].includes(next);
    el('cmmTabs').querySelectorAll('button').forEach(btn => {
      const active = btn.dataset.cmmTab === tab;
      btn.classList.toggle('is-selected', active);
      btn.setAttribute('aria-current', active ? 'page' : 'false');
    });
    doc.querySelectorAll('[data-cmm-view]').forEach(panel => { panel.hidden = panel.dataset.cmmView !== next; });
    message('');
    render();
    const focusTarget = next === 'acknowledge' ? 'cmmAcknowledgment' : next === 'program' ? 'cmmCommandLabel' : next === 'arguments' ? 'cmmWorkingDirectory' : next === 'library' ? 'cmmCommandSearch' : 'cmmReviewBack';
    const extraFocus = { folders: 'cmmNewFolderBtn', folder: 'cmmFolderPath', folderReview: 'cmmFolderReviewBack', files: 'cmmFileSearch', editor: 'cmmEditorPath', fileReview: 'cmmFileReviewBack', filePreview: 'cmmPreviewBack', activity: 'cmmActivitySearch', diagnostics: 'cmmDiagnosticSearch', network: 'cmmNewNetworkBtn', networkRequest: 'cmmNetworkHost', networkReview: 'cmmNetworkReviewBack', commandNetwork: 'cmmCommandNetworkHost', activitySettings: 'cmmRetentionDays', diagnosticSettings: 'cmmDetailedDiagnostics', processes: 'cmmProcessFilter', process: 'cmmProcessBack', hostReview: 'cmmHostReviewBack', commandStatus: 'cmmCommandStatusRefreshBtn', commandSettings: 'cmmDefaultTimeout' };
    el(extraFocus[next] || focusTarget)?.focus({ preventScroll: true });
  }
  async function toggleMode() {
    try {
      if (!canChangeMode()) return toast('Wait for the active task to finish before changing Computer Management Mode.');
      await refresh();
      if (!canChangeMode()) return toast('Agentic activity changed. Finish or stop the task before switching modes.');
      if (state.enabled) {
        await mutate('disable');
        toast('Computer Management Mode is off.', 'success');
      } else if (state.acknowledged) {
        await mutate('enable');
        toast('Computer Management Mode is on.', 'success');
      } else {
        el('cmmAcknowledgment').checked = false;
        showView('acknowledge');
      }
    } catch (error) { toast(error.message || 'Could not change Computer Management Mode.'); }
  }
  async function acknowledge() {
    try {
      if (!el('cmmAcknowledgment').checked || !canChangeMode()) return;
      if (modalGeneration !== state?.generation) throw new Error('The Work Session changed. Open the mode acknowledgment again.');
      await mutate('enable', { acknowledge: true });
      close();
      toast('Computer Management Mode is on. Folder and command permissions are reviewed separately.', 'success');
    } catch (error) { message(error.message || 'Could not enable Computer Management Mode.', true); }
  }
  function detailRow(list, label, value, code = false) {
    const valueNode = node('dd');
    if (code) valueNode.append(node('pre', 'cmm-code', value));
    else valueNode.textContent = String(value);
    list.append(node('dt', '', label), valueNode);
  }
  function commandDetails(command) {
    const details = node('dl', 'cmm-command-details');
    detailRow(details, 'Action', command.action || 'run');
    detailRow(details, 'Executable', command.executable || '', true);
    detailRow(details, 'Arguments (in order)', JSON.stringify(command.args || [], null, 2), true);
    detailRow(details, 'Working directory', command.workingDirectory || '', true);
    if (command.readPaths?.length) detailRow(details, 'Required read paths', command.readPaths.join('\n'), true);
    if (command.writePaths?.length) detailRow(details, 'Required write paths', command.writePaths.join('\n'), true);
    if (command.network?.length) detailRow(details, 'Declared network', command.network.map(networkLabel).join('\n'), true);
    if (command.executableSHA256) {
      const fingerprint = node('details', 'cmm-fingerprint');
      fingerprint.append(node('summary', '', 'Executable identity'), node('pre', 'cmm-code', command.executableSHA256));
      const dd = node('dd'); dd.append(fingerprint); details.append(node('dt', '', 'Verified file'), dd);
    }
    return details;
  }
  function dateText(value) {
    const date = new Date(value);
    return Number.isNaN(date.getTime()) ? '' : date.toLocaleString();
  }
  function commandMatches(command) {
    return !filter || JSON.stringify(command).toLocaleLowerCase().includes(filter);
  }
  function renderLibrary() {
    const grants = Array.isArray(state?.commands) ? state.commands : [];
    const pending = Array.isArray(state?.pending) ? state.pending : [];
    const grantList = el('cmmGrantedList'), pendingList = el('cmmPendingList');
    el('cmmLibraryMode').textContent = state?.enabled ? 'Computer Management Mode is on.' : 'Computer Management Mode is off. Saved approvals remain available to review or revoke.';
    el('cmmHostAvailability').hidden = state?.hostActionsAvailable !== false;
    el('cmmPendingSection').hidden = !pending.length;
    const signature = JSON.stringify([grants, pending, filter, state?.hostActionsAvailable]);
    if (signature === librarySignature) { render(); return; }
    librarySignature = signature;
    // Status polling must not collapse the exact command the user is reading.
    const expanded = new Set(Array.from(grantList.querySelectorAll('details.cmm-grant[open]'), card => card.dataset.grantId));
    const focusedGrant = doc.activeElement?.closest('.cmm-grant')?.dataset.grantId;
    const focusedTag = doc.activeElement?.tagName;
    grantList.replaceChildren(); pendingList.replaceChildren();
    for (const item of pending.filter(item => commandMatches(item.command))) {
      const row = node('div', 'cmm-pending-row');
      const summary = node('div', 'cmm-pending-copy');
      summary.append(node('strong', '', item.command.label || item.command.executable), node('span', '', 'Waiting for your approval' + (item.sensitive ? ' · Fresh approval required' : '')));
      const actions = node('div', 'cmm-row-actions');
      actions.append(button('Review', () => openReview(item), 'primary'), button('Dismiss', () => dismiss(item)));
      row.append(summary, actions); pendingList.append(row);
    }
    const shown = grants.filter(item => commandMatches(item.command));
    for (const grant of shown) {
      const card = node('details', 'cmm-grant');
      card.dataset.grantId = String(grant.id);
      card.open = expanded.has(String(grant.id));
      const summary = node('summary', 'cmm-grant-summary');
      summary.append(node('strong', '', grant.command.label || grant.command.executable), node('span', 'cmm-scope', scopeNames[grant.scope] || grant.scope));
      const body = node('div', 'cmm-grant-body');
      body.append(commandDetails(grant.command));
      if (grant.reason) body.append(node('p', 'cmm-help', grant.reason));
      const footer = node('div', 'cmm-grant-footer');
      const dates = 'Approved ' + dateText(grant.createdAt) + (grant.expiresAt ? ' · Expires ' + dateText(grant.expiresAt) : '');
      const actions = node('div', 'cmm-row-actions');
      // Revoking remains first so refresh can preserve the existing focused control.
      actions.append(button('Revoke Approval', () => revoke(grant), 'danger'));
      if (state?.hostActionsAvailable && ['start', 'run', 'stop', 'force-stop', 'status'].includes(grant.command.action)) {
        const launch = button(grant.command.action === 'stop' || grant.command.action === 'force-stop' || grant.command.action === 'status' ? (grant.hostOperation?.processIdentity ? 'Review Close' : 'Select Process') : 'Review & Run', () => reviewApprovedCommand(grant), 'primary');
        launch.dataset.cmmHostAction = 'execute'; actions.append(launch);
      }
      footer.append(node('span', 'cmm-help', dates), actions);
      body.append(footer); card.append(summary, body); grantList.append(card);
    }
    if (!shown.length) grantList.append(node('p', 'cmm-empty', grants.length ? 'No matching commands.' : 'No commands approved for this project. Each approved command appears here with its exact scope.'));
    el('cmmGrantCount').textContent = String(grants.length);
    if (focusedGrant) {
      const replacement = Array.from(grantList.querySelectorAll('.cmm-grant')).find(card => card.dataset.grantId === focusedGrant);
      replacement?.querySelector(focusedTag === 'BUTTON' ? 'button' : 'summary')?.focus({ preventScroll: true });
    }
    render();
  }
  async function openLibrary() {
    ensureContext();
    if (!context().project) return toast('Select a project first.');
    showView('library');
    librarySignature = '';
    el('cmmGrantedList').replaceChildren(node('p', 'cmm-empty', 'Loading command permissions…'));
    try { await refresh(); renderLibrary(); } catch (_) { /* refresh shows the error */ }
  }
  function openReview(request) {
    ensureContext();
    if (!state?.pending?.some(item => item.id === request.id)) return message('This request is no longer pending. Refresh the command list.', true);
    review = request;
    showView('review');
    el('cmmReviewLabel').textContent = request.command.label || 'Exact command';
    el('cmmReviewCommand').replaceChildren(commandDetails(request.command));
    if (request.operation) el('cmmReviewCommand').append(hostOperationDetails(request.operation));
    el('cmmReviewReason').textContent = request.reason || 'This approval applies only to the exact program, action, arguments, and working directory shown.';
    el('cmmReviewReason').classList.toggle('is-sensitive', !!request.sensitive);
    el('cmmReviewExpires').textContent = request.expiresAt ? 'Review expires: ' + dateText(request.expiresAt) : '';
    const actions = el('cmmApproveActions'); actions.replaceChildren();
    for (const scope of ['once', 'session', 'always']) {
      if (!(request.allowedScopes || []).includes(scope)) continue;
      const labels = { once: 'Allow Once', session: 'Allow for Session', always: 'Allow Always' };
      const btn = button(labels[scope], () => approve(scope), scope === 'once' ? 'primary' : '');
      btn.dataset.cmmApproval = scope;
      btn.title = scopeNames[scope];
      actions.append(btn);
    }
    el('cmmScopeHelp').textContent = request.sensitive ? 'This operation requires a fresh approval each time. Once permits one matching use before the expiry time shown in its approved-command details. Existing saved approvals cannot replace it. Windows security prompts still apply.' : 'Once permits one matching use before the expiry time shown in its approved-command details. Session expires at Work Session reset. Always stays with this project until you revoke it. Changed commands require another approval.';
    render();
  }
  function startNewCommand() {
    if (!canApprove()) return;
    el('cmmCommandForm').reset();
    commandNetwork = []; renderCommandNetwork();
    showView('program');
  }
  function nextCommandStep() {
    if (!el('cmmCommandLabel').reportValidity()) return;
    if (!el('cmmExecutable').reportValidity()) return;
    showView('arguments');
  }
  async function requestReview() {
    const epoch = uiEpoch;
    try {
      if (!el('cmmWorkingDirectory').reportValidity()) return;
      let args;
      try { args = JSON.parse(el('cmmArguments').value); } catch (_) { throw new Error('Arguments must be a JSON array, for example ["-batchmode", "-nographics"]. Use [] for no arguments.'); }
      if (!Array.isArray(args) || args.some(value => typeof value !== 'string')) throw new Error('Each argument must be a string in a JSON array.');
      const argumentSizes = args.map(value => new TextEncoder().encode(value).length);
      if (args.length > 64 || argumentSizes.some(size => size > 4096) || argumentSizes.reduce((total, size) => total + size, 0) > 16384) throw new Error('Use at most 64 arguments, with at most 4,096 bytes each and 16,384 bytes in total.');
      if (!canApprove()) throw new Error('Enable Computer Management Mode and wait for the active task to finish or pause for approval.');
      if (el('cmmCommandNetworkHost').value.trim()) throw new Error('Add the network endpoint to this command, or clear its host field before review.');
      const command = {
        label: el('cmmCommandLabel').value.trim(), action: el('cmmCommandAction').value,
        executable: el('cmmExecutable').value.trim(), args,
        workingDirectory: el('cmmWorkingDirectory').value.trim(),
        readPaths: pathLines('cmmCommandReadPaths'), writePaths: pathLines('cmmCommandWritePaths'), network: commandNetwork.map(intent => ({ ...intent }))
      };
      const result = await mutate('request', { command }, true);
      if (here(epoch)) openReview(result.request);
    } catch (error) { if (here(epoch)) message(error.message || 'Could not prepare command review.', true); }
  }
  async function approve(scope) {
    const epoch = uiEpoch;
    try {
      if (!review || !(review.allowedScopes || []).includes(scope)) return;
      if (modalGeneration !== state?.generation) throw new Error('The Work Session changed. Review the command again.');
      if (!canApprove()) throw new Error('Wait for the active task to finish or pause for approval before approving this command.');
      await mutate('approve', { requestId: review.id, scope }, true);
      if (!here(epoch)) return;
      review = null;
      showView('library'); renderLibrary();
      message('Command permission saved. No command was run.' + continueHelp(), false, !!context().cmmApprovalReady);
    } catch (error) { if (here(epoch)) message(error.message || 'Could not save command permission.', true); }
  }
  async function dismiss(request) {
    try { await mutate('dismiss', { requestId: request.id }, true); renderLibrary(); }
    catch (error) { message(error.message || 'Could not dismiss the request.', true); }
  }
  async function revoke(grant) {
    try {
      await mutate('revoke', { grantId: grant.id }, true);
      renderLibrary(); message('Approval revoked. This command will require permission again.');
    } catch (error) { message(error.message || 'Could not revoke approval.', true); }
  }
  function canApprove() {
    const current = ensureContext();
    const waiting = !!current.cmmApprovalReady;
    return !!current.project && !!state?.enabled && !state?.libraryError && !loading && !saving &&
      (!current.busy || waiting) && (!state?.busy || waiting);
  }
  function pathLines(id) {
    const values = (el(id)?.value || '').split(/\r?\n/).map(value => value.trim()).filter(Boolean);
    if (values.length > 16) throw new Error('Use at most 16 paths in each access list.');
    return values;
  }
  function networkLabel(intent = {}) {
    const host = String(intent.host || '');
    return (intent.mode === 'listen' ? 'Listen on ' : 'Connect to ') + String(intent.protocol || '').toUpperCase() + ' ' + (host.includes(':') && !host.startsWith('[') ? '[' + host + ']' : host) + ':' + String(intent.port || '');
  }
  function networkDetails(intent) {
    const details = node('dl', 'cmm-command-details');
    detailRow(details, 'Direction', intent.mode === 'listen' ? 'Listen on this computer' : 'Outbound connection');
    detailRow(details, 'Protocol', String(intent.protocol || '').toUpperCase());
    detailRow(details, intent.mode === 'listen' ? 'Local bind address' : 'Destination host', intent.host || '', true);
    detailRow(details, 'Port', intent.port || '');
    return details;
  }
  function networkReviewExpired(request) {
    if (!request?.expiresAt) return false;
    const expiry = Date.parse(request.expiresAt);
    return !Number.isFinite(expiry) || expiry <= Date.now();
  }
  function renderNetworkAccess() {
    if (!el('cmmNewNetworkBtn')) return;
    el('cmmNewNetworkBtn').disabled = !canApprove();
    el('cmmNetworkRequestBtn').disabled = !canApprove();
    el('cmmNetworkRefreshBtn').disabled = saving || loading;
    el('cmmCommandNetworkAddBtn').disabled = !canApprove() || commandNetwork.length >= 16;
    el('computerManagementModal').querySelectorAll('[data-cmm-network-approval]').forEach(btn => {
      btn.disabled = !canApprove() || networkReviewExpired(networkReview) || !(state?.pendingNetwork || []).some(item => item.id === networkReview?.id);
    });
    if (view === 'networkReview' && networkReview && (networkReviewExpired(networkReview) || !(state?.pendingNetwork || []).some(item => item.id === networkReview.id)) && !saving) message('This network review has expired or was already answered. Return to Network to request access again.', true);
  }
  function renderNetwork() {
    const grants = Array.isArray(state?.network) ? state.network : [];
    const pending = Array.isArray(state?.pendingNetwork) ? state.pendingNetwork : [];
    el('cmmNetworkStatus').textContent = state?.enabled ? 'Network approvals belong to this project. Exact command permission is still required.' : 'Computer Management Mode is off. Saved endpoints can be reviewed or revoked.';
    el('cmmNetworkPendingSection').hidden = !pending.length;
    el('cmmNetworkCount').textContent = String(grants.length);
    const signature = JSON.stringify([grants, pending]);
    if (signature === networkSignature) { renderNetworkAccess(); return; }
    networkSignature = signature;
    const list = el('cmmNetworkList'), requests = el('cmmNetworkPendingList');
    const expanded = new Set(Array.from(list.querySelectorAll('details[open]'), item => item.dataset.grantId));
    list.replaceChildren(); requests.replaceChildren();
    for (const request of pending) {
      const row = node('div', 'cmm-pending-row'), copy = node('div', 'cmm-pending-copy'), actions = node('div', 'cmm-row-actions');
      copy.append(node('strong', '', networkLabel(request.intent)), node('span', '', request.sensitive ? 'Fresh approval required' : 'Waiting for your approval'));
      actions.append(button('Review', () => openNetworkReview(request), 'primary'), button('Dismiss', () => dismissNetwork(request)));
      row.append(copy, actions); requests.append(row);
    }
    for (const grant of grants) {
      const card = node('details', 'cmm-grant'), summary = node('summary', 'cmm-grant-summary'), body = node('div', 'cmm-grant-body');
      card.dataset.grantId = String(grant.id); card.open = expanded.has(String(grant.id));
      summary.append(node('strong', '', networkLabel(grant.intent)), node('span', 'cmm-scope', scopeNames[grant.scope] || grant.scope));
      body.append(networkDetails(grant.intent));
      if (grant.reason) body.append(node('p', 'cmm-help', grant.reason));
      const footer = node('div', 'cmm-grant-footer'), revokeBtn = button('Revoke Approval', () => revokeNetwork(grant), 'danger');
      revokeBtn.dataset.cmmRevoke = String(grant.id);
      footer.append(node('span', 'cmm-help', 'Approved ' + dateText(grant.createdAt) + (grant.expiresAt ? ' · Expires ' + dateText(grant.expiresAt) : '')), revokeBtn);
      body.append(footer); card.append(summary, body); list.append(card);
    }
    if (!grants.length) list.append(node('p', 'cmm-empty', 'No network endpoints approved for this project.'));
    render();
  }
  async function openNetwork() {
    ensureContext();
    if (!context().project) return toast('Select a project first.');
    showView('network'); networkSignature = '';
    el('cmmNetworkList').replaceChildren(node('p', 'cmm-empty', 'Loading network permissions…'));
    try { await refresh(); if (view === 'network') renderNetwork(); } catch (_) { /* refresh shows the error */ }
  }
  function readNetworkIntent(prefix) {
    const mode = el(prefix + 'Mode').value, protocol = el(prefix + 'Protocol').value;
    const host = el(prefix + 'Host').value.trim(), port = Number(el(prefix + 'Port').value);
    if (!host || host.length > 253 || /[\s/*@?#\\]/.test(host) || host.includes('://')) throw new Error('Enter one exact host name or IP address without a URL, path, credentials, or wildcard.');
    if (!Number.isInteger(port) || port < 1 || port > 65535) throw new Error('Use a port from 1 to 65535.');
    if (!['outbound', 'listen'].includes(mode) || !['http', 'https', 'tcp', 'udp'].includes(protocol)) throw new Error('Choose a supported network direction and protocol.');
    return { mode, protocol, host, port };
  }
  function updateNetworkFields(prefix) {
    const listen = el(prefix + 'Mode').value === 'listen';
    el(prefix + 'HostLabel').textContent = listen ? 'Local bind address' : 'Destination host';
    el(prefix + 'Host').placeholder = listen ? '127.0.0.1 or 0.0.0.0' : 'downloads.example.com';
    el(prefix + 'Help').textContent = listen ? 'Use the address on this computer that should accept connections. Listening beyond loopback needs fresh approval and does not open the firewall.' : 'This permits the exact protocol, host, and port. A changed destination requires its own permission.';
  }
  function startNewNetwork() {
    if (!canApprove()) return;
    el('cmmNetworkForm').reset(); updateNetworkFields('cmmNetwork'); showView('networkRequest');
  }
  async function requestNetwork() {
    const epoch = uiEpoch;
    try {
      if (!canApprove()) return;
      const intent = readNetworkIntent('cmmNetwork');
      const result = await mutate('request', { intents: [intent] }, 'network');
      if (!here(epoch)) return;
      const request = result.requests?.[0];
      if (request) { openNetworkReview(request); if (result.auditWarning) message(result.auditWarning, true); }
      else { showView('network'); renderNetwork(); message('No additional network permission is needed for this endpoint. Exact command approval still applies.'); }
    } catch (error) { if (here(epoch)) message(error.message || 'Could not prepare network permission.', true); }
  }
  function openNetworkReview(request) {
    ensureContext();
    if (!(state?.pendingNetwork || []).some(item => item.id === request.id)) return message('This network request is no longer pending. Refresh Network.', true);
    networkReview = request; showView('networkReview');
    el('cmmNetworkReviewDetails').replaceChildren(networkDetails(request.intent));
    el('cmmNetworkReviewReason').textContent = request.reason || 'This permission applies only to the exact endpoint shown.';
    el('cmmNetworkReviewReason').classList.toggle('is-sensitive', !!request.sensitive);
    el('cmmNetworkReviewExpires').textContent = request.expiresAt ? 'Review expires: ' + dateText(request.expiresAt) : '';
    el('cmmNetworkScopeHelp').textContent = request.sensitive ? 'Listening beyond loopback requires a fresh Once approval. This does not change Windows firewall rules or grant remote computer control.' : 'Once allows one matching command use before expiry. Session ends at Work Session reset. Always stays with this project until revoked. Commands and folders need their own permissions.';
    const actions = el('cmmNetworkApproveActions'); actions.replaceChildren();
    for (const scope of ['once', 'session', 'always']) {
      if (!(request.allowedScopes || []).includes(scope)) continue;
      const labels = { once: 'Allow Once', session: 'Allow for Session', always: 'Allow Always' };
      const btn = button(labels[scope], () => approveNetwork(scope), scope === 'once' ? 'primary' : '');
      btn.dataset.cmmNetworkApproval = scope; btn.title = scopeNames[scope]; actions.append(btn);
    }
    render();
  }
  async function approveNetwork(scope) {
    const epoch = uiEpoch;
    try {
      if (!canApprove() || !networkReview || !(networkReview.allowedScopes || []).includes(scope)) return;
      if (networkReviewExpired(networkReview)) throw new Error('This network review has expired. Return to Network to request access again.');
      const result = await mutate('approve', { requestId: networkReview.id, scope }, 'network');
      if (!here(epoch)) return;
      networkReview = null; showView('network'); renderNetwork();
      message('Network permission saved. Review any pending command permission in Commands before running the action.' + continueHelp() + (result.auditWarning ? ' ' + result.auditWarning : ''), !!result.auditWarning, !!context().cmmApprovalReady);
    } catch (error) { if (here(epoch)) message(error.message || 'Could not save network permission.', true); }
  }
  async function dismissNetwork(request) {
    const epoch = uiEpoch;
    try { const result = await mutate('dismiss', { requestId: request.id }, 'network'); if (here(epoch)) { renderNetwork(); message('Network request dismissed.' + continueHelp() + (result.auditWarning ? ' ' + result.auditWarning : ''), !!result.auditWarning, !!context().cmmApprovalReady); } }
    catch (error) { if (here(epoch)) message(error.message || 'Could not dismiss network request.', true); }
  }
  async function revokeNetwork(grant) {
    const epoch = uiEpoch;
    try { const result = await mutate('revoke', { grantId: grant.id }, 'network'); if (here(epoch)) { renderNetwork(); message('Endpoint approval revoked. Future matching commands will need permission again. This does not stop an already running application.' + (result.auditWarning ? ' ' + result.auditWarning : ''), !!result.auditWarning); } }
    catch (error) { if (here(epoch)) message(error.message || 'Could not revoke network permission.', true); }
  }
  function renderCommandNetwork() {
    const list = el('cmmCommandNetworkList'); if (!list) return;
    list.replaceChildren();
    commandNetwork.forEach((intent, index) => {
      const row = node('div', 'cmm-pending-row');
      row.append(node('span', 'cmm-process-path', networkLabel(intent)), button('Remove', () => { commandNetwork.splice(index, 1); renderCommandNetwork(); renderNetworkAccess(); }));
      list.append(row);
    });
    if (!commandNetwork.length) list.append(node('p', 'cmm-help', 'No additional endpoints declared. AgentGO also checks explicit network addresses in command arguments.'));
  }
  function addCommandNetwork() {
    try {
      if (!canApprove()) return;
      if (commandNetwork.length >= 16) throw new Error('Use at most 16 network endpoints per command.');
      const intent = readNetworkIntent('cmmCommandNetwork');
      if (!commandNetwork.some(item => JSON.stringify(item) === JSON.stringify(intent))) commandNetwork.push(intent);
      renderCommandNetwork(); renderNetworkAccess(); message('Endpoint added to this exact command. Network permission is reviewed separately.');
      el('cmmCommandNetworkHost').value = '';
    } catch (error) { message(error.message || 'Could not add endpoint.', true); }
  }

  function currentFolder() {
    return (state?.folders || []).find(item => item.id === selectedFolder?.id) || null;
  }
  function accessText(item) {
    return [item.read ? 'Read' : '', item.write ? 'Write' : ''].filter(Boolean).join(' + ');
  }
  function here(epoch) { return !!view && epoch === uiEpoch && modalGeneration === state?.generation; }
  function relativeJoin(parent, name) { return parent ? parent.replace(/\/$/, '') + '/' + name : name; }
  function showFolders() { showView('folders'); renderFolders(); }
  async function openFolders() {
    ensureContext();
    if (!context().project) return toast('Select a project first.');
    showView('folders'); folderSignature = '';
    el('cmmFoldersList').replaceChildren(node('p', 'cmm-empty', 'Loading folder permissions…'));
    const epoch = uiEpoch;
    try { await refresh(); if (here(epoch)) renderFolders(); } catch (_) { /* refresh reports failures */ }
  }
  function renderFolders() {
    const folders = state?.folders || [], pending = state?.pendingFolders || [], changes = state?.pendingFiles || [];
    el('cmmFolderMode').textContent = state?.enabled ? 'Access belongs to this project and is available while Computer Management Mode is on.' : 'Computer Management Mode is off. You can review or revoke saved permissions.';
    const signature = JSON.stringify([folders, pending, changes, state?.enabled, context().busy]);
    if (signature === folderSignature) { render(); return; }
    folderSignature = signature;
    const list = el('cmmFoldersList'), pendingList = el('cmmFolderPendingList');
    const expanded = new Set(Array.from(list.querySelectorAll('details[open]'), item => item.dataset.grantId));
    list.replaceChildren(); pendingList.replaceChildren();
    el('cmmFolderPendingSection').hidden = !pending.length && !changes.length;
    for (const request of pending) {
      const row = node('div', 'cmm-pending-row'), copy = node('div', 'cmm-pending-copy');
      copy.append(node('strong', '', request.path), node('span', '', accessText(request) + ' folder access requested'));
      const actions = node('div', 'cmm-row-actions');
      actions.append(button('Review Access', () => openFolderReview(request), 'primary'), button('Dismiss', () => dismissFolder(request)));
      row.append(copy, actions); pendingList.append(row);
    }
    for (const request of changes) {
      const row = node('div', 'cmm-pending-row'), copy = node('div', 'cmm-pending-copy');
      copy.append(node('strong', '', request.path), node('span', '', operationLabel(request) + ' · Waiting for review'));
      const actions = node('div', 'cmm-row-actions');
      actions.append(button('Review Change', () => openFileReview(request), 'primary'), button('Dismiss', () => dismissFile(request)));
      row.append(copy, actions); pendingList.append(row);
    }
    for (const grant of folders) {
      const card = node('details', 'cmm-grant'); card.dataset.grantId = String(grant.id); card.open = expanded.has(String(grant.id));
      const summary = node('summary', 'cmm-grant-summary');
      summary.append(node('strong', '', grant.path), node('span', 'cmm-scope', accessText(grant)));
      const body = node('div', 'cmm-grant-body');
      body.append(node('p', 'cmm-help', scopeNames[grant.scope] || grant.scope));
      const explanation = grant.read && grant.write ? 'Read files and create or change files here. Replacing a file saves a backup; deletion needs its own approval.' : grant.read ? 'Read files and list folders. This permission does not allow changes.' : 'Create files or folders at an exact relative path. Reading or replacing an existing file needs Read and Write in the same permission.';
      body.append(node('p', 'cmm-help', explanation));
      const footer = node('div', 'cmm-grant-footer'), actions = node('div', 'cmm-row-actions');
      const browse = button(grant.read ? 'Open Files' : 'Create in Folder', () => openFolder(grant), 'primary');
      browse.dataset.cmmFileAction = 'open';
      const revokeBtn = button('Revoke Access', () => revokeFolder(grant), 'danger'); revokeBtn.dataset.cmmRevoke = 'folder';
      actions.append(browse, revokeBtn);
      footer.append(node('span', 'cmm-help', 'Approved ' + dateText(grant.createdAt) + (grant.expiresAt ? ' · Expires ' + dateText(grant.expiresAt) : '')), actions);
      body.append(footer); card.append(summary, body); list.append(card);
    }
    if (!folders.length) list.append(node('p', 'cmm-empty', 'No host folders are authorized for this project. Add one folder and choose the access it needs.'));
    el('cmmFolderCount').textContent = String(folders.length);
    render();
  }
  function startNewFolder() {
    if (!canApprove()) return;
    el('cmmFolderForm').reset();
    showView('folder');
  }
  async function requestFolder() {
    const epoch = uiEpoch;
    try {
      if (!canApprove()) throw new Error('Enable Computer Management Mode and finish the active task before adding access.');
      if (!el('cmmFolderPath').reportValidity()) return;
      const read = el('cmmFolderRead').checked, write = el('cmmFolderWrite').checked;
      if (!read && !write) throw new Error('Choose Read, Write, or both.');
      const result = await mutate('request', { path: el('cmmFolderPath').value.trim(), read, write }, 'folders');
      if (here(epoch)) openFolderReview(result.request);
    } catch (error) { if (here(epoch)) message(error.message || 'Could not prepare folder access.', true); }
  }
  function openFolderReview(request) {
    if (!(state?.pendingFolders || []).some(item => item.id === request?.id)) return message('This folder request is no longer pending. Refresh the list.', true);
    folderReview = request;
    showView('folderReview');
    const details = node('dl', 'cmm-command-details');
    detailRow(details, 'Host folder', request.path, true);
    detailRow(details, 'Access', accessText(request));
    detailRow(details, 'Includes', 'Files and subfolders within this folder. Protected or sensitive targets are checked separately.');
    el('cmmFolderReviewDetails').replaceChildren(details);
    el('cmmFolderReviewReason').textContent = request.reason || 'Review the exact folder and access before granting permission. Write access is separate from Read access.';
    el('cmmFolderReviewExpires').textContent = request.expiresAt ? 'Review expires: ' + dateText(request.expiresAt) : '';
    const actions = el('cmmFolderApproveActions'); actions.replaceChildren();
    for (const scope of ['once', 'session', 'always']) {
      if (!(request.allowedScopes || []).includes(scope)) continue;
      const label = { once: 'Allow Once', session: 'Allow for Session', always: 'Allow Always' }[scope];
      const btn = button(label, () => approveFolder(scope), scope === 'session' ? 'primary' : '');
      btn.dataset.cmmFolderApproval = scope; btn.title = scopeNames[scope]; actions.append(btn);
    }
    render();
  }
  async function approveFolder(scope) {
    const epoch = uiEpoch;
    try {
      if (!canApprove() || !folderReview || !(folderReview.allowedScopes || []).includes(scope)) return;
      const result = await mutate('approve', { requestId: folderReview.id, scope }, 'folders');
      if (!here(epoch)) return;
      folderReview = null; showFolders();
      message('Folder access saved. ' + (scope === 'once' ? 'Once permits one matching file operation.' : scope === 'session' ? 'It expires when this Work Session resets.' : 'It stays with this project until you revoke it.') + continueHelp(), false, !!context().cmmApprovalReady);
    } catch (error) { if (here(epoch)) message(error.message || 'Could not save folder access.', true); }
  }
  async function dismissFolder(request) {
    const epoch = uiEpoch;
    try { await mutate('dismiss', { requestId: request.id }, 'folders'); if (here(epoch)) renderFolders(); }
    catch (error) { if (here(epoch)) message(error.message || 'Could not dismiss folder access.', true); }
  }
  async function revokeFolder(grant) {
    const epoch = uiEpoch;
    try { await mutate('revoke', { grantId: grant.id }, 'folders'); if (here(epoch)) { renderFolders(); message('Folder access revoked.'); } }
    catch (error) { if (here(epoch)) message(error.message || 'Could not revoke folder access.', true); }
  }
  function renderFileAccess() {
    const grant = currentFolder(), active = !!grant && !!state?.enabled;
    el('cmmFileRoot').textContent = selectedFolder?.path || '';
    el('cmmFileDirectory').textContent = directory ? '/' + directory : '/';
    el('cmmFileAccessNote').textContent = !active ? 'Access is no longer active. Return to Folders to review your permissions.' : !grant.read ? 'Write-only access: enter a new relative filename or folder name. Reading or editing existing files needs Read and Write in the same permission.' : !grant.write ? 'Read-only access. Add Write permission to create or change files.' : 'Changes apply directly to this host folder after you review them.';
    el('cmmFileSearchWrap').hidden = !grant?.read;
    el('cmmFileOpenRow').hidden = !grant?.read;
    el('cmmFileEntries').hidden = !grant?.read;
    render();
  }
  async function openFolder(grant) {
    if (!state?.enabled || !canChangeMode()) return;
    selectedFolder = grant; directory = ''; documentFile = null;
    el('cmmFileSearch').value = ''; fileSearch = '';
    el('cmmFilePath').value = '';
    showView('files'); renderFileAccess();
    el('cmmFileEntries').replaceChildren();
    if (grant.read) await listFiles('');
  }
  async function listFiles(path = directory) {
    const epoch = uiEpoch, grant = currentFolder();
    if (!grant?.read) return message('This folder needs Read permission to list its files.', true);
    try {
      const response = await mutate('list', { folderId: grant.id, path }, 'files');
      if (!here(epoch)) return;
      directory = String(response.result?.path ?? path).replace(/\\/g, '/');
      if (directory === '.') directory = '';
      const result = response.result || {};
      el('cmmFileEntries').replaceChildren();
      for (const entry of result.entries || []) {
        const row = node('div', 'cmm-file-row'); row.dataset.fileName = String(entry.name).toLocaleLowerCase();
        const kind = entry.kind || 'blocked';
        const target = relativeJoin(directory, entry.name);
        const open = button(entry.name, () => kind === 'directory' ? listFiles(target) : readFile(target), 'cmm-file-name');
        open.dataset.cmmFileAction = 'entry'; open.title = kind === 'directory' ? 'Open folder' : kind === 'file' ? 'Read file' : 'Unavailable file or link';
        if (kind === 'blocked') { open.disabled = true; delete open.dataset.cmmFileAction; }
        row.append(node('span', 'cmm-file-kind', kind === 'directory' ? 'Folder' : kind === 'file' ? 'File' : 'Blocked'), open);
        row.append(node('span', 'cmm-file-size', kind === 'file' && Number.isFinite(entry.bytes) ? formatBytes(entry.bytes) : ''));
        el('cmmFileEntries').append(row);
      }
      if (!(result.entries || []).length) el('cmmFileEntries').append(node('p', 'cmm-empty', 'This folder is empty.'));
      el('cmmFileLimit').textContent = result.truncated ? 'Showing the first 200 entries. Open a known relative path below to reach another file.' : '';
      filterFiles(); renderFileAccess();
    } catch (error) { if (here(epoch)) { message(error.message || 'Could not list this folder.', true); renderFileAccess(); } }
  }
  function filterFiles() {
    el('cmmFileEntries').querySelectorAll('[data-file-name]').forEach(row => { row.hidden = !row.dataset.fileName.includes(fileSearch); });
  }
  function formatBytes(value) { return value >= 1048576 ? (value / 1048576).toFixed(2) + ' MiB' : value >= 1024 ? (value / 1024).toFixed(1) + ' KiB' : value + ' B'; }
  function fileLineEndingStyle(content) {
    const endings = new Set((String(content).match(/\r\n|\r|\n/g) || []).map(value => value === '\r\n' ? 'crlf' : value === '\r' ? 'cr' : 'lf'));
    return endings.size > 1 ? 'mixed' : endings.values().next().value || 'lf';
  }
  function filePreviewMeta(file) {
    const style = { crlf: 'CRLF line endings', cr: 'CR line endings', mixed: 'Mixed line endings · read-only editor' }[file.lineEnding];
    return formatBytes(file.bytes || 0) + ' · UTF-8 text' + (style ? ' · ' + style : '');
  }
  function editorContentValue() {
    const value = el('cmmEditorContent').value.replace(/\r\n|\r/g, '\n');
    return documentFile?.lineEnding === 'crlf' ? value.replace(/\n/g, '\r\n') : documentFile?.lineEnding === 'cr' ? value.replace(/\n/g, '\r') : value;
  }
  async function readFile(path) {
    const epoch = uiEpoch, grant = currentFolder();
    if (!grant?.read) return message('This folder needs Read permission to open a file.', true);
    try {
      const response = await mutate('read', { folderId: grant.id, path }, 'files');
      if (!here(epoch)) return;
      if (response.request) { openFileReview(response.request); return; }
      const result = response.result || {};
      documentFile = { path: result.path ?? path, content: result.content || '', lineEnding: fileLineEndingStyle(result.content || ''), revision: result.revision, bytes: result.bytes, folderId: grant.id };
      showView('filePreview');
      el('cmmPreviewPath').textContent = relativeJoin(grant.path, documentFile.path);
      el('cmmPreviewContent').value = documentFile.content;
      el('cmmPreviewMeta').textContent = filePreviewMeta(documentFile);
      const formatWarning = documentFile.lineEnding === 'mixed' ? 'This file uses mixed line endings. Editing is disabled to preserve its original formatting.' : '';
      if (result.warning || formatWarning) message([result.warning, formatWarning].filter(Boolean).join(' '), true);
      render();
    } catch (error) { if (here(epoch)) message(error.message || 'Could not read this file.', true); }
  }
  function startEditor(operation, existing = false) {
    const grant = currentFolder();
    if (!grant?.write || !canChangeMode()) return;
    if (existing && (!documentFile || !grant.read)) return;
    if (existing && documentFile.lineEnding === 'mixed') return message('This file uses mixed line endings. Editing is disabled to preserve its original formatting.', true);
    editorOperation = operation;
    if (!existing) documentFile = null;
    showView('editor');
    el('cmmTitle').textContent = operation === 'mkdir' ? 'Create a Host Folder' : existing ? 'Edit Host File' : 'Create a Host File';
    el('cmmEditorPath').value = existing ? documentFile.path : directory ? directory + '/' : '';
    el('cmmEditorPath').readOnly = existing;
    el('cmmEditorContent').value = existing ? documentFile.content : '';
    el('cmmEditorContentField').hidden = operation === 'mkdir';
    el('cmmEditorHelp').textContent = operation === 'mkdir' ? 'Enter a new folder path relative to the authorized folder.' : existing ? 'Review the complete replacement before applying it. A backup is saved before replacement.' : 'Enter a new file path relative to the authorized folder. Existing files will not be overwritten by this action.';
    el('cmmEditorRoot').textContent = grant.path;
    updateEditorSize();
    render();
  }
  function updateEditorSize() {
    const bytes = new TextEncoder().encode(editorContentValue()).length;
    el('cmmEditorSize').textContent = formatBytes(bytes) + ' / 1 MiB';
    el('cmmEditorSize').classList.toggle('is-error', bytes > 1048576);
  }
  async function prepareFile(operation = editorOperation) {
    const epoch = uiEpoch, grant = currentFolder();
    try {
      if (!grant?.write || !canChangeMode()) throw new Error('Write access is no longer active. Review the folder permission again.');
      const deleting = operation === 'delete';
      if (!deleting && !el('cmmEditorPath').reportValidity()) return;
      const path = deleting ? documentFile?.path : el('cmmEditorPath').value.trim();
      if (!path) throw new Error('Enter a file or folder path within the authorized folder.');
      const content = operation === 'write' ? editorContentValue() : '';
      if (new TextEncoder().encode(content).length > 1048576) throw new Error('This editor supports UTF-8 text files up to 1 MiB.');
      const fields = { folderId: grant.id, path, operation, expectedRevision: documentFile?.revision || 'missing' };
      if (operation === 'write') fields.content = content;
      const response = await mutate('prepare', fields, 'files');
      if (here(epoch)) openFileReview(response.request);
    } catch (error) { if (here(epoch)) message(error.message || 'Could not prepare the file change. Reopen the file if it has changed.', true); }
  }
  async function backToFiles() {
    showView('files'); renderFileAccess();
    el('cmmFileEntries').replaceChildren();
    if (currentFolder()?.read && canChangeMode()) await listFiles(directory);
  }
  function operationLabel(request) { return request.operation === 'read' ? 'Read file' : request.operation === 'delete' ? 'Delete file' : request.operation === 'mkdir' ? 'Create folder' : request.existed ? 'Replace file' : 'Create file'; }
  function openFileReview(request) {
    if (!(state?.pendingFiles || []).some(item => item.id === request?.id)) return message('This change is no longer pending. Refresh the folder list.', true);
    fileReview = request;
    showView('fileReview');
    if (request.operation === 'read') el('cmmTitle').textContent = 'Review File Access';
    const grant = (state.folders || []).find(item => item.id === request.folderId);
    const details = node('dl', 'cmm-command-details');
    detailRow(details, 'Operation', operationLabel(request));
    detailRow(details, 'Requested by', request.source === 'builder' ? 'Builder AI' : 'You');
    detailRow(details, 'Host folder', grant?.path || request.folderPath || selectedFolder?.path || 'Access must be approved', true);
    detailRow(details, 'Relative path', request.path, true);
    if (request.operation === 'write') detailRow(details, 'New size', formatBytes(request.bytes ?? new TextEncoder().encode(request.content || '').length));
    if (request.existed && ['write', 'delete'].includes(request.operation)) detailRow(details, 'Backup', 'A backup is required before this file is changed.');
    el('cmmFileReviewDetails').replaceChildren(details);
    el('cmmFileReviewReason').textContent = request.reason || (request.operation === 'read' ? 'This file needs your approval before its contents are read.' : request.operation === 'delete' ? 'This deletes the exact file shown. Deletion always needs your approval.' : 'Review this exact change. It will be applied directly to the host folder.');
    if (request.operation === 'read' && request.source === 'builder') el('cmmFileReviewReason').textContent += ' Allowing this read shares the file with the selected Builder AI when you continue the task.';
    el('cmmFileReviewReason').classList.toggle('is-sensitive', !!request.sensitive || request.operation === 'delete');
    el('cmmFileReviewContentField').hidden = request.operation !== 'write';
    el('cmmFileReviewContent').value = request.content || '';
    el('cmmFileReviewExpires').textContent = request.expiresAt ? 'Review expires: ' + dateText(request.expiresAt) : '';
    el('cmmFileApplyBtn').textContent = request.operation === 'read' ? 'Approve and Read File' : request.operation === 'delete' ? 'Approve and Delete File' : 'Approve and Apply Change';
    el('cmmFileApplyBtn').classList.toggle('danger', request.operation === 'delete');
    render();
  }
  async function executeFile() {
    const epoch = uiEpoch;
    try {
      if (!canApprove() || !fileReview) return;
      const response = await mutate('execute', { requestId: fileReview.id }, 'files');
      if (!here(epoch)) return;
      const result = response.result || {};
      if (fileReview.operation === 'read') {
        const request = fileReview;
        selectedFolder = (state.folders || []).find(item => item.id === request.folderId) || { id: request.folderId, path: request.folderPath || '' };
        documentFile = { path: result.path ?? request.path, content: result.content || '', lineEnding: fileLineEndingStyle(result.content || ''), revision: result.revision, bytes: result.bytes, folderId: request.folderId };
        fileReview = null;
        showView('filePreview');
        el('cmmPreviewPath').textContent = relativeJoin(selectedFolder.path, documentFile.path);
        el('cmmPreviewContent').value = documentFile.content;
        el('cmmPreviewMeta').textContent = filePreviewMeta(documentFile);
        const formatWarning = documentFile.lineEnding === 'mixed' ? ' This file uses mixed line endings. Editing is disabled to preserve its original formatting.' : '';
        message((result.warning || 'Read approved.') + formatWarning + continueHelp(), !!result.warning || !!formatWarning, !!context().cmmApprovalReady);
        render();
        return;
      }
      fileReview = documentFile = null;
      showFolders();
      const text = result.backupId ? 'Change applied. Backup saved: ' + result.backupId + '.' : 'Change applied.';
      message(text + (result.warning ? ' ' + result.warning : ' The result has been recorded in Recent Activity.') + continueHelp(), !!result.warning, !!context().cmmApprovalReady);
    } catch (error) {
      if (here(epoch)) {
        const outcome = error.payload?.result;
        let text = error.isNetworkError || error.name === 'TimeoutError' ? 'The result could not be confirmed. Check Recent Activity and the current file before attempting another change.' : (error.message || 'The file operation could not be completed.');
        if (outcome?.warning) text += ' ' + outcome.warning;
        if (outcome?.backupId) text += ' Backup saved: ' + outcome.backupId + '.';
        text += ' Reopen the file to review its current version.';
        message(text, true);
      }
    }
  }
  async function dismissFile(request = fileReview) {
    const epoch = uiEpoch;
    try {
      if (!request) return;
      await mutate('dismiss', { requestId: request.id }, 'files');
      if (!here(epoch)) return;
      fileReview = null; showFolders(); message('File change dismissed.' + continueHelp(), false, !!context().cmmApprovalReady);
    } catch (error) { if (here(epoch)) message(error.message || 'Could not dismiss the file change.', true); }
  }
  const defaultActivitySettings = { retentionDays: 30, maxMB: 50, segmentMB: 5, detailedDiagnostics: false, diagnosticRetentionDays: 7 };
  function canEditActivitySettings() {
    const current = ensureContext(), waiting = !!current.cmmApprovalReady;
    return !!current.project && !!state?.generation && activitySettingsReady && !saving && !loading && !activityLoading && (!current.busy || waiting) && (!state?.busy || waiting);
  }
  function renderActivityAccess() {
    if (!el('cmmActivitySearchBtn')) return;
    const blocked = saving || loading || activityLoading || activityExporting;
    for (const prefix of ['cmmActivity', 'cmmDiagnostic']) {
      for (const suffix of ['SearchBtn', 'RefreshBtn', 'SettingsBtn']) el(prefix + suffix).disabled = blocked;
      el(prefix + 'PreviousBtn').disabled = blocked || !activityPages.length;
      el(prefix + 'NextBtn').disabled = blocked || !activityPage?.hasMore || !activityPage?.nextCursor;
      el(prefix + 'ExportBtn').disabled = blocked || !activityRequest || !activityPage?.entries?.length;
    }
    el('cmmActivitySettingsSaveBtn').disabled = !canEditActivitySettings();
    el('cmmActivitySettingsNext').disabled = saving || activityLoading || !activitySettingsReady;
    el('cmmActivitySettingsDefaults').disabled = saving || activityLoading || !activitySettingsReady;
    el('cmmDiagnosticRetentionDays').disabled = !el('cmmDetailedDiagnostics').checked || saving || activityLoading;
  }
  function activityPrefix() { return activityKind === 'diagnostics' ? 'cmmDiagnostic' : 'cmmActivity'; }
  function activityParameters(cursor = '') {
    const prefix = activityPrefix();
    return { project: context().project, generation: state?.generation || '', kind: activityKind, q: el(prefix + 'Search').value.trim(), action: activityKind === 'activity' ? el('cmmActivityAction').value.trim() : '', result: el(prefix + 'Result').value.trim(), limit: '50', cursor };
  }
  function activityURL(parameters, exporting = false) {
    const query = new URLSearchParams();
    Object.entries(parameters).forEach(([key, value]) => { if (value !== '') query.set(key, String(value)); });
    if (exporting) query.set('export', 'jsonl');
    return endpoint + '/activity?' + query.toString();
  }
  async function showActivity(kind = 'activity') {
    if (typeof kind !== 'string') kind = 'activity';
    ensureContext();
    if (!context().project) return toast('Select a project first.');
    activityKind = kind === 'diagnostics' ? 'diagnostics' : 'activity';
    activityPage = activityRequest = null; activityPages = []; activityCursor = '';
    showView(activityKind === 'diagnostics' ? 'diagnostics' : 'activity');
    const epoch = uiEpoch;
    try {
      if (!state?.generation) await refresh();
      if (here(epoch)) return await readActivity('');
      return false;
    } catch (error) { if (here(epoch)) message(error.message || 'Could not read Computer Management history.', true); return false; }
  }
  async function readActivity(cursor = '', parameters = null) {
    const epoch = uiEpoch, expected = key(context()), serial = ++activityReadSerial;
    const prefix = activityPrefix(), query = parameters || activityParameters(cursor);
    activityLoading = true; renderActivityAccess();
    el(prefix + 'List').replaceChildren(node('p', 'cmm-empty', 'Loading ' + (activityKind === 'diagnostics' ? 'diagnostics' : 'activity') + '…'));
    try {
      const result = await bridge.api(activityURL(query));
      if (serial !== activityReadSerial || !here(epoch) || expected !== key(context())) return false;
      if (result.project && result.project !== context().project) throw new Error('The active project changed. Reopen its history.');
      activityPage = { ...result, entries: Array.isArray(result.entries) ? result.entries : [] };
      activitySettings = result.settings || activitySettings || { ...defaultActivitySettings };
      activityCursor = cursor; activityRequest = { ...query };
      renderActivityPage(); return true;
    } catch (error) {
      if (serial === activityReadSerial && here(epoch)) {
        activityPage = activityRequest = null;
        el(prefix + 'List').replaceChildren(node('p', 'cmm-empty', 'History could not be loaded.'));
        message(error.message || 'Could not read Computer Management history.', true);
      }
      return false;
    } finally { if (serial === activityReadSerial) { activityLoading = false; renderActivityAccess(); } }
  }
  function renderActivityPage() {
    const prefix = activityPrefix(), list = el(prefix + 'List'), entries = activityPage?.entries || [];
    list.replaceChildren();
    for (const entry of entries) {
      const card = node('details', 'cmm-grant'), summary = node('summary', 'cmm-grant-summary');
      summary.append(node('strong', '', activityKind === 'diagnostics' ? entry.stage || 'Diagnostic' : entry.action || 'Host action'), node('span', 'cmm-scope', entry.result || 'Recorded'), node('span', 'cmm-activity-time', dateText(entry.timestamp)));
      const details = node('dl', 'cmm-command-details');
      if (entry.folderPath) detailRow(details, 'Host folder', entry.folderPath, true);
      if (entry.path) detailRow(details, entry.folderPath ? 'Relative path' : 'Path', entry.path, true);
      if (entry.source) detailRow(details, 'Requested by', entry.source);
      if (entry.bytes !== undefined) detailRow(details, 'Size', formatBytes(entry.bytes));
      if (entry.backupId) detailRow(details, 'Backup ID', entry.backupId, true);
      if (entry.errorCode) detailRow(details, 'Result detail', entry.errorCode);
      if (entry.operationId) detailRow(details, 'Operation ID', entry.operationId, true);
      if (entry.pid) detailRow(details, 'PID', entry.pid);
      if (entry.processIdentity) detailRow(details, 'Process identity', entry.processIdentity, true);
      if (entry.timeoutMinutes && (entry.command?.action === 'run' || entry.action === 'command_extend')) detailRow(details, entry.action === 'command_extend' ? 'Extension' : 'Command timeout', entry.timeoutMinutes + ' minutes');
      if (Number.isInteger(entry.exitCode)) detailRow(details, 'Exit code', entry.exitCode);
      const body = node('div', 'cmm-grant-body'); body.append(details);
      if (entry.command) body.append(commandDetails(entry.command));
      if (entry.intent) body.append(networkDetails(entry.intent));
      if (activityKind === 'diagnostics') {
        if (entry.message) body.append(node('p', 'cmm-help', entry.message));
        if (entry.output) { const output = node('pre', 'cmm-command-output', entry.output); output.tabIndex = 0; output.setAttribute('aria-label', 'Redacted diagnostic output'); body.append(output); }
        if (entry.truncated) body.append(node('p', 'cmm-help', 'The diagnostic output was limited before storage.'));
      }
      card.append(summary, body); list.append(card);
    }
    if (!entries.length) list.append(node('p', 'cmm-empty', activityKind === 'diagnostics' ? 'No matching detailed diagnostics. New details are recorded only while enabled.' : 'No matching Computer Management activity has been recorded for this project.'));
    const settings = activitySettings || defaultActivitySettings;
    const days = activityKind === 'diagnostics' ? settings.diagnosticRetentionDays : (activityPage?.retentionDays || settings.retentionDays);
    el(prefix + 'Retention').textContent = 'Page ' + (activityPages.length + 1) + ' · ' + entries.length + ' entries · Up to ' + days + ' days within a shared ' + formatBytes(activityPage?.maxBytes || settings.maxMB * 1048576) + ' project log limit.';
    el(prefix + 'Page').textContent = 'Page ' + (activityPages.length + 1) + (activityPage?.hasMore ? ' · More available' : ' · End of results');
    if (activityKind === 'diagnostics') el('cmmDiagnosticMode').textContent = settings.detailedDiagnostics ? 'Detailed diagnostics are on for this project. Outputs are bounded and secrets are redacted before storage.' : 'Detailed diagnostics are off. Previously recorded details remain available until their retention limit.';
    renderActivityAccess();
  }
  async function searchActivity() {
    activityPages = []; activityCursor = ''; activityPage = activityRequest = null;
    await readActivity('');
  }
  async function nextActivityPage() {
    if (activityLoading || !activityPage?.hasMore || !activityPage.nextCursor || !activityRequest) return;
    const previous = activityCursor, next = activityPage.nextCursor, query = { ...activityRequest, cursor: next };
    activityPages.push(previous);
    if (!await readActivity(next, query)) activityPages.pop();
    renderActivityAccess();
  }
  async function previousActivityPage() {
    if (activityLoading || !activityPages.length || !activityRequest) return;
    const previous = activityPages.pop(), query = { ...activityRequest, cursor: previous };
    if (!await readActivity(previous, query)) activityPages.push(previous);
    renderActivityAccess();
  }
  async function exportActivityPage() {
    if (activityLoading || activityExporting || !activityRequest || !activityPage?.entries?.length) return;
    const epoch = uiEpoch, expected = key(context()), generation = state?.generation, project = context().project, kind = activityKind, pageNumber = activityPages.length + 1;
    // Capture the exact records the user is viewing. A new log entry or retention
    // between this click and the permission check must not change the export.
    const records = activityPage.entries.map(entry => JSON.stringify(entry));
    const text = records.join('\n') + '\n';
    activityExporting = true; renderActivityAccess();
    try {
      if (new TextEncoder().encode(text).length > 16 * 1048576) throw new Error('This history page is too large to export.');
      for (const line of records) {
        const entry = JSON.parse(line);
        if (!entry || typeof entry !== 'object' || Array.isArray(entry) || typeof entry.timestamp !== 'string') throw new Error('The history page contained an invalid record. Refresh history before exporting.');
      }
      // Reauthenticate the captured project/generation without rereading logs.
      const checked = await bridge.api(endpoint + '/activity-settings?' + new URLSearchParams({ project, generation }));
      if (!here(epoch) || expected !== key(context()) || generation !== state?.generation) return;
      if (!checked?.ok || checked.project !== project) throw new Error('The active project could not be verified. Reopen history before exporting.');
      const blob = new Blob([text], { type: 'application/x-ndjson;charset=utf-8' }), url = global.URL.createObjectURL(blob), link = node('a');
      link.href = url; link.download = 'AgentGO-' + kind + '-page-' + pageNumber + '.jsonl';
      doc.body.append(link); link.click(); link.remove(); global.setTimeout(() => global.URL.revokeObjectURL(url), 1000);
      message('Exported the redacted ' + (kind === 'diagnostics' ? 'diagnostics' : 'activity') + ' records shown on this page.');
    } catch (error) { if (here(epoch) && expected === key(context())) message(error.message || 'Could not export history.', true); }
    finally { if (here(epoch)) { activityExporting = false; renderActivityAccess(); } }
  }
  function populateActivitySettings(settings) {
    el('cmmRetentionDays').value = String(settings.retentionDays);
    el('cmmLogMaxMB').value = String(settings.maxMB);
    el('cmmLogSegmentMB').value = String(settings.segmentMB);
    el('cmmDetailedDiagnostics').checked = !!settings.detailedDiagnostics;
    el('cmmDiagnosticRetentionDays').value = String(settings.diagnosticRetentionDays);
    renderActivityAccess();
  }
  async function openActivitySettings() {
    activitySettingsReady = false;
    showView('activitySettings');
    const epoch = uiEpoch, expected = key(context()), serial = ++activityReadSerial;
    activityLoading = true; renderActivityAccess();
    try {
      const result = await bridge.api(endpoint + '/activity-settings?' + new URLSearchParams({ project: context().project, generation: state?.generation || '' }));
      if (serial !== activityReadSerial || !here(epoch) || expected !== key(context())) return;
      if (result.project && result.project !== context().project) throw new Error('The active project changed. Reopen Activity Settings.');
      if (!result.settings) throw new Error('Activity settings could not be loaded.');
      activitySettings = { ...result.settings }; activitySettingsReady = true; populateActivitySettings(activitySettings);
    } catch (error) { if (serial === activityReadSerial && here(epoch)) message(error.message || 'Could not load activity settings.', true); }
    finally { if (serial === activityReadSerial) { activityLoading = false; renderActivityAccess(); } }
  }
  function activitySettingNumber(id, label, min, max) {
    const value = Number(el(id).value);
    if (!Number.isInteger(value) || value < min || value > max) throw new Error(label + ' must be a whole number from ' + min + ' to ' + max + '.');
    return value;
  }
  function readActivitySettings() {
    const settings = {
      retentionDays: activitySettingNumber('cmmRetentionDays', 'Activity retention', 1, 365),
      maxMB: activitySettingNumber('cmmLogMaxMB', 'Storage limit', 5, 500),
      segmentMB: activitySettingNumber('cmmLogSegmentMB', 'Log segment size', 1, 25),
      detailedDiagnostics: el('cmmDetailedDiagnostics').checked,
      diagnosticRetentionDays: activitySettingNumber('cmmDiagnosticRetentionDays', 'Diagnostic retention', 1, 90)
    };
    if (settings.segmentMB > settings.maxMB) throw new Error('A log segment cannot be larger than the total storage limit.');
    return settings;
  }
  function nextActivitySettings() {
    try { readActivitySettings(); showView('diagnosticSettings'); }
    catch (error) { message(error.message, true); }
  }
  async function saveActivitySettings() {
    const epoch = uiEpoch, expected = key(context()), generation = state?.generation;
    try {
      if (!canEditActivitySettings()) return;
      const settings = readActivitySettings();
      const result = await mutate('save', { settings }, 'activity-settings');
      if (!here(epoch)) return;
      activitySettings = { ...(result.settings || settings) };
      const refreshed = await showActivity(activityKind);
      if (expected === key(context()) && generation === state?.generation && (view === 'activity' || view === 'diagnostics')) {
        const status = refreshed ? 'Activity settings saved for this project. Older logs are rotated within these limits; permissions and backups are kept.' : 'Activity settings were saved, but history could not be refreshed. Use Refresh to read it again.';
        message(status + (result.warning ? ' ' + result.warning : ''), !refreshed || !!result.warning);
      }
    } catch (error) { if (here(epoch)) message(error.message || 'Could not save activity settings.', true); }
  }

  const runningHostStatus = status => ['queued', 'running', 'starting', 'stopping'].includes(status);
  function defaultHostTimeout() {
    const value = Number(hostState?.settings?.timeoutMinutes);
    return Number.isInteger(value) && value > 0 ? value : 60;
  }
  function renderHostAccess() {
    if (!el('cmmProcessRefreshBtn')) return;
    const canAct = canApprove() && !!state?.hostActionsAvailable && !hostLoading;
    el('computerManagementModal').querySelectorAll('[data-cmm-host-action]').forEach(btn => { btn.disabled = !canAct; });
    el('cmmProcessRefreshBtn').disabled = !canAct;
    el('cmmProcessInspectBtn').disabled = !canAct || !selectedProcess;
    el('cmmProcessStopBtn').disabled = !canAct || !selectedProcess?.identity || !selectedProcess?.executable;
    el('cmmProcessForceBtn').disabled = !canAct || !selectedProcess?.identity || !selectedProcess?.executable;
    el('cmmHostExecuteBtn').disabled = !canAct || !preparedHost || (!!preparedHost.force && !el('cmmForceAcknowledge').checked);
    el('cmmDefaultTimeoutSaveBtn').disabled = !canAct;
    el('cmmCommandSettingsBtn').disabled = saving || loading || hostLoading || !state?.hostActionsAvailable;
    el('cmmCommandProgressBtn').disabled = saving || loading || hostLoading || !state?.hostActionsAvailable;
    el('cmmCommandStatusRefreshBtn').disabled = saving || loading || hostLoading;
    const active = hostState?.active;
    el('cmmExtendBtn').disabled = saving || hostLoading || !state?.enabled || !active?.operationId || !runningHostStatus(active.status);
    el('cmmProcessesUnavailable').hidden = !!state?.hostActionsAvailable;
    el('cmmProcessMode').textContent = state?.enabled ? '' : 'Enable Computer Management Mode before requesting a process snapshot.';
  }
  async function refreshHost({ silent = false } = {}) {
    const current = ensureContext(), expected = key(current), generation = state?.generation;
    if (!current.project || !generation || hostLoading || saving) return null;
    const epoch = uiEpoch, request = ++hostReadSerial;
    hostLoading = true; renderHostAccess();
    try {
      const result = await bridge.api(endpoint + '/host?project=' + encodeURIComponent(current.project) + '&generation=' + encodeURIComponent(generation));
      if (request !== hostReadSerial || expected !== key(context()) || generation !== state?.generation || !here(epoch)) return null;
      if (result.project !== current.project || result.generation !== generation) throw new Error('The Work Session changed. Reopen Computer Management.');
      hostState = result;
      if (view === 'commandStatus') renderCommandProgress();
      return result;
    } catch (error) {
      if (!silent && here(epoch)) message(error.message || 'Could not read host command progress.', true);
      return null;
    } finally {
      if (request === hostReadSerial) { hostLoading = false; renderHostAccess(); }
    }
  }
  async function openProcesses() {
    showView('processes');
    el('cmmProcessFilter').value = processFilter;
    renderProcessList();
    const epoch = uiEpoch;
    try { await refresh(); if (here(epoch)) renderHostAccess(); } catch (_) { /* state refresh reports errors */ }
  }
  function renderProcessList() {
    const list = el('cmmProcessList'); list.replaceChildren();
    for (const process of processRows) {
      const row = node('div', 'cmm-process-row');
      const copy = node('div', 'cmm-process-copy');
      copy.append(node('strong', '', process.name || 'Process ' + process.pid), node('span', 'cmm-help', 'PID ' + process.pid + (process.status ? ' · ' + process.status : '')));
      if (process.executable) copy.append(node('code', 'cmm-process-path', process.executable));
      const inspect = button('Inspect', () => inspectProcess(process), 'primary'); inspect.dataset.cmmHostAction = 'inspect';
      row.append(copy, inspect); list.append(row);
    }
    if (!processRows.length) list.append(node('p', 'cmm-empty', processSnapshotAt ? 'No matching processes were returned. Change the filter and refresh.' : 'Select Refresh Processes to request a current snapshot from this computer.'));
    el('cmmProcessSnapshot').textContent = processSnapshotAt ? 'Snapshot: ' + dateText(processSnapshotAt) + '. Refresh to see changes.' : 'Processes are read only when you request them. The Monitor stays unchanged.';
    renderHostAccess();
  }
  async function listProcesses() {
    const epoch = uiEpoch;
    try {
      if (!canApprove() || !state?.hostActionsAvailable) return;
      processFilter = el('cmmProcessFilter').value.trim();
      const response = await mutate('processes', { filter: processFilter }, 'host');
      if (!here(epoch)) return;
      processRows = Array.isArray(response.processes) ? response.processes : [];
      processSnapshotAt = new Date().toISOString();
      renderProcessList();
      el('cmmProcessLimit').textContent = response.truncated ? 'The snapshot reached its limit. Enter a more specific application name or path and refresh.' : '';
    } catch (error) { if (here(epoch)) message(error.message || 'Could not inspect host processes.', true); }
  }
  function processDetails(process) {
    const details = node('dl', 'cmm-command-details');
    detailRow(details, 'Application', process.name || 'Process');
    detailRow(details, 'PID', process.pid);
    if (process.parentPid !== undefined) detailRow(details, 'Parent PID', process.parentPid);
    detailRow(details, 'Executable', process.executable || 'Not available to AgentGO', true);
    if (process.status) detailRow(details, 'Status', process.status);
    if (process.identity) detailRow(details, 'Process identity', process.identity, true);
    return details;
  }
  async function inspectProcess(process = selectedProcess) {
    const epoch = uiEpoch;
    try {
      if (!process || !canApprove()) return;
      const response = await mutate('inspect', { pid: process.pid }, 'host');
      if (!here(epoch)) return;
      if (!response.process?.pid) throw new Error('The process is no longer available. Refresh Processes to check again.');
      selectedProcess = response.process;
      showView('process');
      el('cmmProcessDetails').replaceChildren(processDetails(selectedProcess));
      el('cmmProcessIdentityHelp').textContent = selectedProcess.identity && selectedProcess.executable ? 'AgentGO checks this process identity again before closing it. The application may have changed since this snapshot.' : 'AgentGO cannot verify this process well enough to close it. It may be protected or already stopped.';
      renderHostAccess();
    } catch (error) { if (here(epoch)) message(error.message || 'Could not inspect this process.', true); }
  }
  function executableDirectory(path) {
    const index = Math.max(path.lastIndexOf('/'), path.lastIndexOf('\\'));
    if (index === 0) return path.slice(0, 1);
    if (index === 2 && path[1] === ':') return path.slice(0, 3);
    return index > 0 ? path.slice(0, index) : '';
  }
  function reviewProcessStop(force = false) {
    if (!selectedProcess?.identity || !selectedProcess?.executable || !canApprove()) return;
    const operation = {
      command: { label: (force ? 'Force stop ' : 'Close ') + (selectedProcess.name || 'application'), action: force ? 'force-stop' : 'stop', executable: selectedProcess.executable, args: [], workingDirectory: executableDirectory(selectedProcess.executable), readPaths: [], writePaths: [] },
      pid: selectedProcess.pid, processIdentity: selectedProcess.identity, force, timeoutMinutes: defaultHostTimeout()
    };
    showHostReview(operation);
  }
  async function reviewApprovedCommand(grant) {
    if (!canApprove() || !state?.hostActionsAvailable) return;
    if (['stop', 'force-stop', 'status'].includes(grant.command.action) && !grant.hostOperation?.processIdentity) {
      processFilter = grant.command.executable || grant.command.label || '';
      await openProcesses();
      message('Refresh Processes, then inspect the application you want to close. A current process identity is required.');
      return;
    }
    const operation = grant.hostOperation ? { ...grant.hostOperation, command: grant.command } : { command: grant.command, timeoutMinutes: defaultHostTimeout() };
    showHostReview(operation);
    const previousTimeout = el('cmmHostTimeout').value;
    await refreshHost();
    if (view === 'hostReview' && preparedHost === operation && !grant.hostOperation?.timeoutMinutes && el('cmmHostTimeout').value === previousTimeout) el('cmmHostTimeout').value = String(defaultHostTimeout());
  }
  function hostOperationDetails(operation) {
    const details = node('dl', 'cmm-command-details');
    if (operation.pid) detailRow(details, 'Target PID', operation.pid);
    if (operation.processIdentity) detailRow(details, 'Process identity', operation.processIdentity, true);
    if (operation.command?.action === 'run' && operation.timeoutMinutes) detailRow(details, 'Command timeout', operation.timeoutMinutes + ' minutes');
    if (operation.force) detailRow(details, 'Close method', 'Force termination — unsaved work can be lost');
    return details;
  }
  function showHostReview(operation) {
    preparedHost = operation;
    showView('hostReview');
    el('cmmHostReviewDetails').replaceChildren(commandDetails(operation.command), hostOperationDetails(operation));
    const action = operation.command.action;
    el('cmmHostReviewHelp').textContent = operation.force ? 'Force termination can discard unsaved work and interrupt writes. This needs a fresh approval for this exact process each time.' : action === 'start' ? 'Start this application independently. Once launch is confirmed, it can keep running after the task or browser closes. Emergency Stop for a later task will not close it.' : action === 'stop' ? 'Ask this exact process to close gracefully. If it cannot close, AgentGO reports that result. Force termination requires a separate review.' : 'Run this exact command on this computer. AgentGO waits locally and reports output without repeated AI calls. Emergency Stop cancels this foreground command.';
    el('cmmHostTimeoutField').hidden = action !== 'run';
    el('cmmHostTimeout').value = String(operation.timeoutMinutes || defaultHostTimeout());
    el('cmmForceWarning').hidden = !operation.force;
    el('cmmForceAcknowledge').checked = false;
    el('cmmHostExecuteBtn').textContent = operation.force ? 'Request Force Stop' : action === 'start' ? 'Start Application' : action === 'stop' ? 'Request Graceful Close' : 'Run Command';
    el('cmmHostExecuteBtn').classList.toggle('danger', !!operation.force);
    renderHostAccess();
  }
  function timeoutValue(id, label) {
    const value = Number(el(id).value);
    if (!Number.isInteger(value) || value < 1 || value > 1440) throw new Error(label + ' must be a whole number from 1 to 1,440 minutes.');
    return value;
  }
  async function executeHost() {
    const epoch = uiEpoch;
    try {
      if (!preparedHost || !canApprove()) return;
      if (preparedHost.force && !el('cmmForceAcknowledge').checked) return;
      const operation = { ...preparedHost };
      if (operation.command.action === 'run') operation.timeoutMinutes = timeoutValue('cmmHostTimeout', 'Command timeout');
      const response = await mutate('execute', { operation }, 'host');
      if (!here(epoch)) return;
      const result = response.result || {};
      if (Array.isArray(result.networkRequests) && result.networkRequests.length) {
        await refresh();
        if (!here(epoch)) return;
        const pending = (state.pendingNetwork || []).find(item => item.id === result.networkRequests[0]?.id);
        if (pending) openNetworkReview(pending); else { showView('network'); renderNetwork(); }
        message('This action needs network permission. Review any pending command permission in Commands as well, then explicitly run it or continue the task.', false, !!context().cmmApprovalReady);
        return;
      }
      if (result.approvalRequired || result.request) {
        // An execution request can only create a review; the user approves and explicitly runs it later.
        const pending = result.request;
        await refresh();
        if (!here(epoch)) return;
        const request = (state.pending || []).find(item => item.id === pending?.id) || pending;
        if (!request) throw new Error(result.error || 'This command needs permission. Open Commands and review the pending request.');
        openReview(request);
        return;
      }
      preparedHost = null;
      selectedOperationId = result.operationId || '';
      hostState = { settings: hostState?.settings || { timeoutMinutes: 60 }, active: runningHostStatus(result.status) ? result : null, results: [result] };
      showView('commandStatus'); renderCommandProgress();
      await refreshHost();
      await refresh({ silent: true });
    } catch (error) {
      if (here(epoch)) message(error.isNetworkError || error.name === 'TimeoutError' ? 'The action result could not be confirmed. Open Command Progress or Recent Activity before trying it again.' : (error.message || 'Could not execute this host action.'), true);
    }
  }
  async function openCommandProgress() {
    showView('commandStatus');
    renderCommandProgress();
    if (!state?.generation) {
      try { await refresh(); } catch (_) { return; }
    }
    if (view !== 'commandStatus') return;
    await refreshHost();
  }
  function durationText(started, finished) {
    const from = Date.parse(started), to = finished ? Date.parse(finished) : Date.now();
    if (!Number.isFinite(from) || !Number.isFinite(to)) return '';
    const seconds = Math.max(0, Math.floor((to - from) / 1000));
    return Math.floor(seconds / 60) + 'm ' + String(seconds % 60).padStart(2, '0') + 's';
  }
  function renderCommandProgress() {
    const results = Array.isArray(hostState?.results) ? hostState.results : [];
    const active = hostState?.active;
    const chosen = (active?.operationId === selectedOperationId ? active : null) || results.find(item => item.operationId === selectedOperationId) || active || results[0];
    const select = el('cmmCommandResultSelect');
    const all = active ? [active, ...results.filter(item => item.operationId !== active.operationId)] : results;
    const signature = JSON.stringify(all.map(item => [item.operationId, item.command?.label, item.action, item.status]));
    if (select.dataset.options !== signature) {
      select.replaceChildren();
      for (const result of all) {
        const option = node('option', '', (result.command?.label || result.action || 'Host action') + ' · ' + (result.status || 'Recorded'));
        option.value = result.operationId || ''; select.append(option);
      }
      select.dataset.options = signature;
    }
    if (chosen?.operationId) { select.value = chosen.operationId; selectedOperationId = chosen.operationId; }
    el('cmmCommandResultField').hidden = all.length < 2;
    el('cmmCommandStatus').textContent = chosen ? (chosen.command?.label || chosen.action || 'Host action') + ' · ' + (chosen.status || 'Recorded') : 'No host command result is available in this Work Session.';
    const meta = [];
    if (chosen?.startedAt) meta.push('Elapsed ' + durationText(chosen.startedAt, chosen.finishedAt));
    if (chosen?.action === 'run' && chosen.deadline && runningHostStatus(chosen.status)) meta.push('Deadline ' + dateText(chosen.deadline));
    if (chosen?.action === 'run' && chosen.timeoutMinutes) meta.push('Timeout ' + chosen.timeoutMinutes + ' min');
    if (Number.isInteger(chosen?.exitCode)) meta.push('Exit code ' + chosen.exitCode);
    if (chosen?.pid) meta.push('PID ' + chosen.pid);
    el('cmmCommandStatusMeta').textContent = meta.join(' · ');
    const output = el('cmmCommandOutput'), bottom = output.scrollTop + output.clientHeight >= output.scrollHeight - 30;
    output.textContent = chosen?.output || '';
    if (bottom) output.scrollTop = output.scrollHeight;
    el('cmmCommandOutputField').hidden = !chosen?.output;
    el('cmmCommandOutputLimit').textContent = chosen?.truncated ? 'Output was limited. This view contains the retained, redacted excerpt.' : chosen ? 'Output is bounded and redacted before display. Viewing progress does not call the AI.' : '';
    el('cmmCommandOutcome').textContent = [chosen?.error, chosen?.warning].filter(Boolean).join(' ');
    el('cmmCommandOutcome').hidden = !el('cmmCommandOutcome').textContent;
    const independent = chosen?.action === 'start' && !runningHostStatus(chosen?.status);
    el('cmmIndependentHelp').hidden = !independent;
    el('cmmExtendSection').hidden = !active || !runningHostStatus(active.status) || active.action !== 'run';
    el('cmmActiveCommandLabel').textContent = active?.command?.label || 'Active foreground command';
    renderHostAccess();
  }
  async function extendCommand() {
    const epoch = uiEpoch;
    try {
      const active = hostState?.active;
      if (!active?.operationId || !runningHostStatus(active.status)) return;
      const minutes = timeoutValue('cmmExtendMinutes', 'Extension');
      await mutate('extend', { operationId: active.operationId, minutes }, 'host');
      if (!here(epoch)) return;
      await refreshHost();
      if (here(epoch)) message('Added ' + minutes + ' minutes to the active command timeout. This does not change AI spending limits.');
    } catch (error) { if (here(epoch)) message(error.message || 'Could not extend the command timeout.', true); }
  }
  async function openCommandSettings() {
    showView('commandSettings');
    const epoch = uiEpoch;
    el('cmmDefaultTimeout').value = String(defaultHostTimeout());
    const previousTimeout = el('cmmDefaultTimeout').value;
    const result = await refreshHost();
    if (result && here(epoch) && el('cmmDefaultTimeout').value === previousTimeout) el('cmmDefaultTimeout').value = String(defaultHostTimeout());
  }
  async function saveCommandTimeout() {
    const epoch = uiEpoch;
    try {
      if (!canApprove()) return;
      const timeoutMinutes = timeoutValue('cmmDefaultTimeout', 'Default timeout');
      await mutate('timeout', { timeoutMinutes }, 'host');
      if (!here(epoch)) return;
      hostState = { ...(hostState || {}), settings: { timeoutMinutes } };
      message('Default host command timeout saved for this project: ' + timeoutMinutes + ' minutes. Active commands keep their current deadline.');
    } catch (error) { if (here(epoch)) message(error.message || 'Could not save the command timeout.', true); }
  }

  async function allowProjectTask() {
    try {
      if (saving) { toast('Wait for the Computer Management change to finish before starting a task.'); return false; }
      const fresh = await refresh();
      if (!fresh) return false;
      if (fresh.enabled && fresh.hostActionsAvailable === false && !fresh.fileActionsAvailable) {
        toast('Host actions are not available in this version. Turn off Computer Management Mode to run a project task.');
        return false;
      }
      return true;
    } catch (_) { return false; }
  }

  const markup = `
<div id="computerManagementModal" class="cmm-modal" hidden role="dialog" aria-modal="true" aria-labelledby="cmmTitle" aria-describedby="cmmProject">
 <section class="cmm-dialog">
  <header class="cmm-dialog-head"><div><h2 id="cmmTitle">Approved Commands</h2><p id="cmmProject"></p></div><button id="cmmClose" class="cmm-close" type="button" aria-label="Close Computer Management window">×</button></header>
  <div class="cmm-dialog-body">
   <nav id="cmmTabs" class="cmm-tabs" aria-label="Computer Management sections"><button type="button" class="cmm-button" data-cmm-tab="folders">Folders</button><button type="button" class="cmm-button" data-cmm-tab="library">Commands</button><button type="button" class="cmm-button" data-cmm-tab="processes">Processes</button><button type="button" class="cmm-button" data-cmm-tab="network">Network</button><button type="button" class="cmm-button" data-cmm-tab="activity">Activity</button></nav>
   <p id="cmmMessage" class="cmm-message" role="status" hidden></p><div id="cmmReturnTerminal" class="cmm-message-actions" hidden><button type="button" class="cmm-button" id="cmmReturnTerminalBtn">Return to Terminal</button></div>
   <section data-cmm-view="acknowledge" hidden>
    <p>Computer Management applies only to the computer running AgentGO. You can use its web interface from another device.</p>
    <p>Commands and file access need your permission. Saved command approvals belong to this project. Sensitive system changes still need a fresh approval and any required Windows security prompt.</p>
    <p>Turning this mode on grants no command, folder, or network access. Commands use AgentGO’s existing operating system permissions; application checks are not an operating system sandbox.</p>
    <label class="cmm-ack"><input type="checkbox" id="cmmAcknowledgment"><span>I understand and want to enable Computer Management Mode for this Work Session.</span></label>
    <div class="cmm-actions"><button type="button" class="cmm-button" data-cmm-close>Cancel</button><button type="button" class="cmm-button primary" id="cmmEnableBtn" disabled>Enable Computer Management</button></div>
   </section>
   <section data-cmm-view="library" hidden>
    <p id="cmmLibraryMode" class="cmm-help"></p>
    <p id="cmmHostAvailability" class="cmm-help">Host command execution is unavailable on this platform. Saved exact command permissions can still be reviewed here.</p>
    <div class="cmm-host-tools"><button type="button" class="cmm-button" id="cmmCommandProgressBtn">Command Progress</button><button type="button" class="cmm-button" id="cmmCommandSettingsBtn">Command Timeout</button></div>
    <div class="cmm-library-tools"><label class="cmm-search-label"><span class="cmm-sr-only">Search approved commands</span><input type="search" id="cmmCommandSearch" placeholder="Search commands, programs, or paths…" autocomplete="off"></label><button type="button" class="cmm-button" id="cmmRefreshBtn">Refresh</button><button type="button" class="cmm-button primary" id="cmmNewCommandBtn">Add Command</button></div>
    <section id="cmmPendingSection" hidden><h3>Waiting for approval</h3><div id="cmmPendingList"></div></section>
    <h3>Approved commands <span id="cmmGrantCount" class="cmm-count">0</span></h3><div id="cmmGrantedList"></div>
   </section>
   <section data-cmm-view="folders" hidden>
    <p id="cmmFolderMode" class="cmm-help"></p>
    <div class="cmm-library-tools cmm-folder-tools"><span class="cmm-help">Read and Write are separate permissions.</span><button type="button" class="cmm-button" id="cmmFoldersRefreshBtn">Refresh</button><button type="button" class="cmm-button primary" id="cmmNewFolderBtn">Add Folder</button></div>
    <section id="cmmFolderPendingSection" hidden><h3>Waiting for your review</h3><div id="cmmFolderPendingList"></div></section>
    <h3>Authorized folders <span class="cmm-count" id="cmmFolderCount">0</span></h3><div id="cmmFoldersList"></div>
   </section>
   <form id="cmmFolderForm" autocomplete="off">
    <section data-cmm-view="folder" hidden>
     <p class="cmm-help">Choose a folder on the computer running AgentGO. Access applies to its files and subfolders.</p>
     <label class="cmm-field">Full host folder path<input id="cmmFolderPath" required maxlength="4096" spellcheck="false" placeholder="C:\\Servers\\V-Rising"></label>
     <div class="cmm-permission-options">
      <label class="cmm-access-choice"><input type="checkbox" id="cmmFolderRead" checked><span><strong>Read</strong><span class="cmm-help">List folders and read text files.</span></span></label>
      <label class="cmm-access-choice"><input type="checkbox" id="cmmFolderWrite"><span><strong>Write</strong><span class="cmm-help">Create or change files. Editing existing files needs Read and Write in the same permission.</span></span></label>
     </div>
     <div class="cmm-actions"><button type="button" class="cmm-button" id="cmmFolderBack">Back to Folders</button><button type="button" class="cmm-button primary" id="cmmFolderRequestBtn">Review Access</button></div>
    </section>
   </form>
   <section data-cmm-view="folderReview" hidden>
    <p id="cmmFolderReviewReason" class="cmm-review-reason"></p><div id="cmmFolderReviewDetails"></div><p class="cmm-help" id="cmmFolderReviewExpires"></p>
    <p class="cmm-help">Once allows one file operation. Session ends at Work Session reset. Always stays with this project until revoked. Deleting files and sensitive changes still require a separate approval.</p>
    <div class="cmm-actions"><button type="button" class="cmm-button" id="cmmFolderReviewBack">Back to Folders</button><div class="cmm-approve-actions" id="cmmFolderApproveActions"></div></div>
   </section>
   <section data-cmm-view="files" hidden>
    <p id="cmmFileRoot" class="cmm-code"></p><p id="cmmFileAccessNote" class="cmm-help"></p>
    <div class="cmm-library-tools"><button type="button" class="cmm-button" id="cmmFilesBack">Folders</button><button type="button" class="cmm-button" id="cmmFileUpBtn">↑ Up</button><span class="cmm-directory" id="cmmFileDirectory">/</span><button type="button" class="cmm-button" id="cmmFileRefreshBtn">Refresh</button></div>
    <label class="cmm-field" id="cmmFileSearchWrap"><span class="cmm-sr-only">Filter loaded files</span><input type="search" id="cmmFileSearch" placeholder="Filter these files…" autocomplete="off"></label>
    <div id="cmmFileEntries" class="cmm-file-list"></div><p id="cmmFileLimit" class="cmm-help"></p>
    <div id="cmmFileOpenRow" class="cmm-open-path"><label class="cmm-field"><span>Open a relative file path</span><input id="cmmFilePath" maxlength="1024" spellcheck="false" placeholder="config/server.json"></label><button type="button" class="cmm-button" id="cmmFileOpenBtn">Open</button></div>
    <div class="cmm-actions"><button type="button" class="cmm-button" id="cmmDirNewBtn">New Folder</button><button type="button" class="cmm-button primary" id="cmmFileNewBtn">New Text File</button></div>
   </section>
   <section data-cmm-view="filePreview" hidden>
    <p id="cmmPreviewPath" class="cmm-code"></p><p id="cmmPreviewMeta" class="cmm-help"></p>
    <label class="cmm-field"><span class="cmm-sr-only">File content</span><textarea id="cmmPreviewContent" class="cmm-file-content" rows="14" spellcheck="false" readonly></textarea></label>
    <div class="cmm-actions"><button type="button" class="cmm-button" id="cmmPreviewBack">Back to Folder</button><button type="button" class="cmm-button danger" id="cmmDeleteCurrentBtn">Review Delete</button><button type="button" class="cmm-button primary" id="cmmEditCurrentBtn">Edit File</button></div>
   </section>
   <section data-cmm-view="editor" hidden>
    <p id="cmmEditorRoot" class="cmm-code"></p><p id="cmmEditorHelp" class="cmm-help"></p>
    <label class="cmm-field">Relative path<input id="cmmEditorPath" required maxlength="1024" spellcheck="false" placeholder="config/server.json"></label>
    <label class="cmm-field" id="cmmEditorContentField">File content<span id="cmmEditorSize" class="cmm-help"></span><textarea id="cmmEditorContent" class="cmm-file-content" rows="14" spellcheck="false"></textarea></label>
    <div class="cmm-actions"><button type="button" class="cmm-button" id="cmmEditorBack">Cancel Draft</button><button type="button" class="cmm-button primary" id="cmmFilePrepareBtn">Review Change</button></div>
   </section>
   <section data-cmm-view="fileReview" hidden>
    <p id="cmmFileReviewReason" class="cmm-review-reason"></p><div id="cmmFileReviewDetails"></div>
    <label class="cmm-field" id="cmmFileReviewContentField">Exact replacement content<textarea id="cmmFileReviewContent" class="cmm-file-content" rows="12" spellcheck="false" readonly></textarea></label>
    <p id="cmmFileReviewExpires" class="cmm-help"></p><p class="cmm-help">AgentGO checks the file again before applying this exact change. If it has changed since review, reopen it and prepare a new change.</p>
    <div class="cmm-actions"><button type="button" class="cmm-button" id="cmmFileReviewBack">Back to Folders</button><button type="button" class="cmm-button" id="cmmFileDismissBtn">Dismiss Change</button><button type="button" class="cmm-button primary" id="cmmFileApplyBtn">Approve and Apply Change</button></div>
   </section>
   <section data-cmm-view="activity" hidden>
    <p class="cmm-help">Commands, approvals, file changes, and results for this project. Activity survives Work Session reset.</p>
    <div class="cmm-host-tools"><button type="button" class="cmm-button" id="cmmOpenDiagnosticsBtn">Detailed Diagnostics</button><button type="button" class="cmm-button" id="cmmActivitySettingsBtn">Activity Settings</button></div>
    <div class="cmm-library-tools"><label class="cmm-search-label"><span class="cmm-sr-only">Search activity</span><input type="search" id="cmmActivitySearch" maxlength="200" placeholder="Search actions, paths, or operation IDs…" autocomplete="off"></label><button type="button" class="cmm-button primary" id="cmmActivitySearchBtn">Search</button><button type="button" class="cmm-button" id="cmmActivityRefreshBtn">Refresh</button></div>
    <details class="cmm-log-filters"><summary>Filter activity</summary><div class="cmm-endpoint-grid"><label class="cmm-field">Exact action<input id="cmmActivityAction" maxlength="80" placeholder="e.g. command_run" autocomplete="off"></label><label class="cmm-field">Exact result<input id="cmmActivityResult" maxlength="160" placeholder="e.g. completed" autocomplete="off"></label></div><p class="cmm-help">Leave fields blank to include all. Press Search to apply.</p></details>
    <div id="cmmActivityList"></div><p id="cmmActivityRetention" class="cmm-help"></p>
    <div class="cmm-log-navigation"><button type="button" class="cmm-button" id="cmmActivityPreviousBtn">Previous</button><span id="cmmActivityPage" class="cmm-help" role="status"></span><button type="button" class="cmm-button" id="cmmActivityNextBtn">Next</button><button type="button" class="cmm-button" id="cmmActivityExportBtn">Export This Page</button></div><p class="cmm-help">Exports contain the redacted JSONL records on this page with the active filters.</p>
   </section>
   <section data-cmm-view="diagnostics" hidden>
    <p id="cmmDiagnosticMode" class="cmm-help"></p>
    <div class="cmm-host-tools"><button type="button" class="cmm-button" id="cmmDiagnosticsBack">Back to Activity</button><button type="button" class="cmm-button" id="cmmDiagnosticSettingsBtn">Activity Settings</button></div>
    <div class="cmm-library-tools"><label class="cmm-search-label"><span class="cmm-sr-only">Search detailed diagnostics</span><input type="search" id="cmmDiagnosticSearch" maxlength="200" placeholder="Search stages, output, or operation IDs…" autocomplete="off"></label><button type="button" class="cmm-button primary" id="cmmDiagnosticSearchBtn">Search</button><button type="button" class="cmm-button" id="cmmDiagnosticRefreshBtn">Refresh</button></div>
    <details class="cmm-log-filters"><summary>Filter diagnostics</summary><label class="cmm-field">Exact result<input id="cmmDiagnosticResult" maxlength="160" placeholder="e.g. failed" autocomplete="off"></label><p class="cmm-help">Leave blank to include all. Press Search to apply.</p></details>
    <div id="cmmDiagnosticList"></div><p id="cmmDiagnosticRetention" class="cmm-help"></p>
    <div class="cmm-log-navigation"><button type="button" class="cmm-button" id="cmmDiagnosticPreviousBtn">Previous</button><span id="cmmDiagnosticPage" class="cmm-help" role="status"></span><button type="button" class="cmm-button" id="cmmDiagnosticNextBtn">Next</button><button type="button" class="cmm-button" id="cmmDiagnosticExportBtn">Export This Page</button></div>
   </section>
   <section data-cmm-view="activitySettings" hidden>
    <p class="cmm-help">Choose how much activity this project keeps. The shared storage limit includes detailed diagnostics. Lower limits remove older log records; permissions and backups are kept separately.</p>
    <label class="cmm-field cmm-number-field">Activity retention (days)<input id="cmmRetentionDays" type="number" min="1" max="365" step="1" value="30"><span class="cmm-help">Default: 30 days.</span></label>
    <label class="cmm-field cmm-number-field">Total log storage (MiB)<input id="cmmLogMaxMB" type="number" min="5" max="500" step="1" value="50"><span class="cmm-help">Default: 50 MiB per project. Oldest logs rotate first.</span></label>
    <label class="cmm-field cmm-number-field">Log segment size (MiB)<input id="cmmLogSegmentMB" type="number" min="1" max="25" step="1" value="5"><span class="cmm-help">Default: 5 MiB. Smaller segments allow rotation in smaller steps.</span></label>
    <div class="cmm-actions"><button type="button" class="cmm-button" id="cmmActivitySettingsBack">Cancel</button><button type="button" class="cmm-button" id="cmmActivitySettingsDefaults">Use Defaults</button><button type="button" class="cmm-button primary" id="cmmActivitySettingsNext">Next →</button></div>
   </section>
   <section data-cmm-view="diagnosticSettings" hidden>
    <p class="cmm-help">Activity records what happened. Detailed diagnostics can also retain bounded command output and error context when you are investigating a problem.</p>
    <label class="cmm-access-choice"><input type="checkbox" id="cmmDetailedDiagnostics"><span><strong>Keep detailed diagnostics</strong><span class="cmm-help">Off by default. Known secrets are redacted before storage. Review an export before sharing it.</span></span></label>
    <label class="cmm-field cmm-number-field cmm-diagnostic-retention">Diagnostic retention (days)<input id="cmmDiagnosticRetentionDays" type="number" min="1" max="90" step="1" value="7"><span class="cmm-help">Default: 7 days, within the shared project log storage limit.</span></label>
    <p class="cmm-help">Turning this off stops new detailed records. Existing diagnostics remain until their age or size limit.</p>
    <div class="cmm-actions"><button type="button" class="cmm-button" id="cmmDiagnosticSettingsBack">Previous</button><button type="button" class="cmm-button primary" id="cmmActivitySettingsSaveBtn">Save Activity Settings</button></div>
   </section>
   <section data-cmm-view="network" hidden>
    <p id="cmmNetworkStatus" class="cmm-help"></p>
    <p class="cmm-help">AgentGO reviews declared endpoints before launching a command. These checks do not sandbox a program’s network traffic. Remote computer administration remains unavailable.</p>
    <div class="cmm-library-tools"><button type="button" class="cmm-button" id="cmmNetworkRefreshBtn">Refresh</button><button type="button" class="cmm-button primary" id="cmmNewNetworkBtn">Add Endpoint</button></div>
    <section id="cmmNetworkPendingSection" hidden><h3>Waiting for your review</h3><div id="cmmNetworkPendingList"></div></section><h3>Approved endpoints <span class="cmm-count" id="cmmNetworkCount">0</span></h3><div id="cmmNetworkList"></div>
   </section>
   <form id="cmmNetworkForm" autocomplete="off"><section data-cmm-view="networkRequest" hidden>
    <p class="cmm-help">Choose one exact endpoint. Adding a permission does not run a command, open a firewall port, or contact a server.</p>
<div class="cmm-endpoint-grid"><label class="cmm-field">Direction<select id="cmmNetworkMode"><option value="outbound">Outbound connection</option><option value="listen">Listen on this computer</option></select></label><label class="cmm-field">Protocol<select id="cmmNetworkProtocol"><option value="https">HTTPS</option><option value="http">HTTP</option><option value="tcp">TCP</option><option value="udp">UDP</option></select></label></div>
     <label class="cmm-field"><span id="cmmNetworkHostLabel">Destination host</span><input id="cmmNetworkHost" maxlength="253" spellcheck="false" placeholder="downloads.example.com"></label><label class="cmm-field cmm-number-field">Port<input id="cmmNetworkPort" type="number" min="1" max="65535" step="1" value="443"></label><p class="cmm-help" id="cmmNetworkHelp">This permits the exact protocol, host, and port. A changed destination requires its own permission.</p>
    <div class="cmm-actions"><button type="button" class="cmm-button" id="cmmNetworkBack">Back to Network</button><button type="button" class="cmm-button primary" id="cmmNetworkRequestBtn">Review Endpoint</button></div>
   </section></form>
   <section data-cmm-view="networkReview" hidden>
    <p id="cmmNetworkReviewReason" class="cmm-review-reason"></p><div id="cmmNetworkReviewDetails"></div><p class="cmm-help" id="cmmNetworkReviewExpires"></p><p class="cmm-help" id="cmmNetworkScopeHelp"></p>
    <div class="cmm-actions"><button type="button" class="cmm-button" id="cmmNetworkReviewBack">Back to Network</button><div id="cmmNetworkApproveActions" class="cmm-approve-actions"></div></div>
   </section>
   <section data-cmm-view="processes" hidden>
    <p class="cmm-help">Inspect applications on the computer running AgentGO. Choose an application to review its identity before requesting a close.</p>
    <p id="cmmProcessesUnavailable" class="cmm-review-reason" hidden>Native host process controls are unavailable on this platform.</p><p id="cmmProcessMode" class="cmm-help"></p>
    <div class="cmm-library-tools"><label class="cmm-search-label"><span class="cmm-sr-only">Filter host process snapshot</span><input type="search" id="cmmProcessFilter" maxlength="200" placeholder="Application name, executable path, or PID…" autocomplete="off"></label><button type="button" class="cmm-button primary" id="cmmProcessRefreshBtn">Refresh Processes</button></div>
    <p id="cmmProcessSnapshot" class="cmm-help"></p><div id="cmmProcessList" class="cmm-process-list"></div><p id="cmmProcessLimit" class="cmm-help"></p>
   </section>
   <section data-cmm-view="process" hidden>
    <div id="cmmProcessDetails"></div><p id="cmmProcessIdentityHelp" class="cmm-help"></p>
    <div class="cmm-actions"><button type="button" class="cmm-button" id="cmmProcessBack">Back to Processes</button><button type="button" class="cmm-button" id="cmmProcessInspectBtn">Inspect Again</button><button type="button" class="cmm-button primary" id="cmmProcessStopBtn">Review Graceful Close</button></div>
    <details class="cmm-force-option"><summary>Application will not close?</summary><p class="cmm-help">Try a graceful close first. Force termination can lose unsaved work and interrupt writes; it requires a separate approval.</p><button type="button" class="cmm-button danger" id="cmmProcessForceBtn">Review Force Stop</button></details>
   </section>
   <section data-cmm-view="hostReview" hidden>
    <p id="cmmHostReviewHelp" class="cmm-review-reason"></p><div id="cmmHostReviewDetails"></div>
    <label id="cmmHostTimeoutField" class="cmm-field cmm-number-field">Command timeout (minutes)<input id="cmmHostTimeout" type="number" min="1" max="1440" step="1" value="60"><span class="cmm-help">The host waits without repeated AI calls. You can explicitly extend an active command from Command Progress.</span></label>
    <label id="cmmForceWarning" class="cmm-ack" hidden><input id="cmmForceAcknowledge" type="checkbox"><span>I understand that force termination can lose unsaved work in this application.</span></label>
    <div class="cmm-actions"><button type="button" class="cmm-button" id="cmmHostReviewBack">Back</button><button type="button" class="cmm-button primary" id="cmmHostExecuteBtn">Run Command</button></div>
   </section>
   <section data-cmm-view="commandStatus" hidden>
    <div class="cmm-library-tools"><strong id="cmmCommandStatus" class="cmm-command-status" role="status"></strong><button type="button" class="cmm-button" id="cmmCommandStatusRefreshBtn">Refresh Progress</button></div>
    <label id="cmmCommandResultField" class="cmm-field" hidden>Results in this Work Session<select id="cmmCommandResultSelect"></select></label>
    <p id="cmmCommandStatusMeta" class="cmm-help"></p><p id="cmmCommandOutcome" class="cmm-message is-error" hidden></p>
    <section id="cmmCommandOutputField" hidden><h3>Command output</h3><pre id="cmmCommandOutput" class="cmm-command-output" tabindex="0" aria-label="Redacted command output"></pre></section><p id="cmmCommandOutputLimit" class="cmm-help"></p>
    <p id="cmmIndependentHelp" class="cmm-review-reason" hidden>This is the launch result, not a live application monitor. Use Processes when you need to check or close the application later.</p>
    <section id="cmmExtendSection" class="cmm-timeout-section" hidden><h3>Extend the active command</h3><p id="cmmActiveCommandLabel" class="cmm-help"></p><div class="cmm-open-path"><label class="cmm-field">Additional minutes<input id="cmmExtendMinutes" type="number" min="1" max="1440" step="1" value="30"></label><button type="button" class="cmm-button" id="cmmExtendBtn">Extend Timeout</button></div><p class="cmm-help">This changes the local command deadline only. AI spending limits still apply. Use Emergency Stop to cancel the foreground task.</p></section>
   </section>
   <section data-cmm-view="commandSettings" hidden>
    <p class="cmm-help">Long installations or downloads can wait locally without repeated AI calls. The default applies to new foreground host commands in this project.</p>
    <label class="cmm-field cmm-number-field">Default command timeout (minutes)<input id="cmmDefaultTimeout" type="number" min="1" max="1440" step="1" value="60"><span class="cmm-help">Default: 60 minutes. This is separate from AI inference timeouts and spending limits.</span></label>
    <div class="cmm-actions"><button type="button" class="cmm-button" id="cmmCommandSettingsBack">Back to Commands</button><button type="button" class="cmm-button primary" id="cmmDefaultTimeoutSaveBtn">Save Default</button></div>
   </section>
   <form id="cmmCommandForm" autocomplete="off">
    <section data-cmm-view="program" hidden>
     <p class="cmm-help">Choose one exact command to review. Adding it never runs the program.</p>
     <label class="cmm-field">Name <span class="cmm-help">A name that identifies this exact command</span><input id="cmmCommandLabel" required maxlength="160" placeholder="Start V Rising"></label>
     <label class="cmm-field">Action<select id="cmmCommandAction"><option value="start">Start application independently</option><option value="run">Run foreground command</option></select></label>
     <p class="cmm-help">To close an application, open Processes and inspect its current identity.</p>
     <label class="cmm-field">Full executable path<input id="cmmExecutable" required maxlength="4096" spellcheck="false" placeholder="C:\\Servers\\V-Rising\\VRisingServer.exe"></label>
     <div class="cmm-actions"><button type="button" class="cmm-button" id="cmmProgramBack">Back to Commands</button><button type="button" class="cmm-button primary" id="cmmProgramNext">Next →</button></div>
    </section>
    <section data-cmm-view="arguments" hidden>
     <label class="cmm-field">Working directory<input id="cmmWorkingDirectory" required maxlength="4096" spellcheck="false" placeholder="C:\\Servers\\V-Rising"></label>
     <label class="cmm-field">Exact arguments<span class="cmm-help">A JSON array of strings, in order. Use [] if no arguments are needed.</span><textarea id="cmmArguments" rows="5" spellcheck="false" maxlength="32768">[]</textarea></label>
     <p class="cmm-help">Example: ["-batchmode", "-nographics"]. File and folder access is requested separately; this command approval does not grant general access to its working directory.</p>
     <details class="cmm-command-paths"><summary>Required file or folder access</summary><p class="cmm-help">List full host paths this exact command needs, one per line. These paths must also be covered by the project's authorized folders.</p><label class="cmm-field">Read paths<textarea id="cmmCommandReadPaths" rows="3" maxlength="32768" spellcheck="false"></textarea></label><label class="cmm-field">Write paths<textarea id="cmmCommandWritePaths" rows="3" maxlength="32768" spellcheck="false"></textarea></label></details>
     <div class="cmm-actions"><button type="button" class="cmm-button" id="cmmArgumentsBack">Previous</button><button type="button" class="cmm-button primary" id="cmmArgumentsNext">Next →</button></div>
    </section>
    <section data-cmm-view="commandNetwork" hidden>
     <p class="cmm-help">Declare any destinations this command contacts or local ports it listens on. You can leave this empty for a local command. AgentGO also checks explicit addresses in the arguments.</p>
     <div id="cmmCommandNetworkList"></div>
     <details id="cmmCommandNetworkFields" class="cmm-command-paths"><summary>Add a network endpoint</summary><p class="cmm-help">These declarations become part of the exact command. Endpoint approvals are reviewed separately.</p>
<div class="cmm-endpoint-grid"><label class="cmm-field">Direction<select id="cmmCommandNetworkMode"><option value="outbound">Outbound connection</option><option value="listen">Listen on this computer</option></select></label><label class="cmm-field">Protocol<select id="cmmCommandNetworkProtocol"><option value="https">HTTPS</option><option value="http">HTTP</option><option value="tcp">TCP</option><option value="udp">UDP</option></select></label></div>
     <label class="cmm-field"><span id="cmmCommandNetworkHostLabel">Destination host</span><input id="cmmCommandNetworkHost" maxlength="253" spellcheck="false" placeholder="downloads.example.com"></label><label class="cmm-field cmm-number-field">Port<input id="cmmCommandNetworkPort" type="number" min="1" max="65535" step="1" value="443"></label><p class="cmm-help" id="cmmCommandNetworkHelp">This permits the exact protocol, host, and port. A changed destination requires its own permission.</p>
     <div class="cmm-actions"><button type="button" class="cmm-button" id="cmmCommandNetworkAddBtn">Add Endpoint to Command</button></div></details>
     <div class="cmm-actions"><button type="button" class="cmm-button" id="cmmCommandNetworkBack">Previous</button><button type="button" class="cmm-button primary" id="cmmRequestReviewBtn">Review Permission</button></div>
    </section>
   </form>
   <section data-cmm-view="review" hidden>
    <h3 id="cmmReviewLabel"></h3><p id="cmmReviewReason" class="cmm-review-reason"></p><div id="cmmReviewCommand"></div><p id="cmmReviewExpires" class="cmm-help"></p><p id="cmmScopeHelp" class="cmm-help"></p>
    <div class="cmm-actions"><button type="button" class="cmm-button" id="cmmReviewBack">Back to Commands</button><div id="cmmApproveActions" class="cmm-approve-actions"></div></div>
   </section>
  </div>
 </section>
</div>`;
  doc.body.insertAdjacentHTML('beforeend', markup);
  el('computerManagementModeBtn').addEventListener('click', toggleMode);
  el('cmmCommandsBtn').addEventListener('click', openFolders);
  el('cmmClose').addEventListener('click', close);
  el('cmmReturnTerminalBtn').addEventListener('click', close);
  doc.querySelectorAll('[data-cmm-close]').forEach(btn => btn.addEventListener('click', close));
  el('cmmAcknowledgment').addEventListener('change', render);
  el('cmmEnableBtn').addEventListener('click', acknowledge);
  el('cmmRefreshBtn').addEventListener('click', () => refresh().catch(() => {}));
  el('cmmNewCommandBtn').addEventListener('click', startNewCommand);
  el('cmmProgramNext').addEventListener('click', nextCommandStep);
  el('cmmArgumentsBack').addEventListener('click', () => showView('program'));
  el('cmmArgumentsNext').addEventListener('click', () => { if (!el('cmmWorkingDirectory').reportValidity()) return; updateNetworkFields('cmmCommandNetwork'); renderCommandNetwork(); showView('commandNetwork'); });
  el('cmmCommandNetworkBack').addEventListener('click', () => showView('arguments'));
  el('cmmCommandNetworkAddBtn').addEventListener('click', addCommandNetwork);
  el('cmmProgramBack').addEventListener('click', () => { showView('library'); renderLibrary(); });
  el('cmmReviewBack').addEventListener('click', () => { review = null; showView('library'); renderLibrary(); });
  el('cmmRequestReviewBtn').addEventListener('click', requestReview);
  el('cmmCommandForm').addEventListener('submit', event => event.preventDefault());
  el('cmmCommandSearch').addEventListener('input', event => { filter = event.target.value.trim().toLocaleLowerCase(); renderLibrary(); });
  el('cmmTabs').querySelectorAll('button').forEach(btn => btn.addEventListener('click', () => {
    if (btn.dataset.cmmTab === 'folders') openFolders();
    else if (btn.dataset.cmmTab === 'activity') showActivity();
    else if (btn.dataset.cmmTab === 'processes') openProcesses();
    else if (btn.dataset.cmmTab === 'network') openNetwork();
    else openLibrary();
  }));
  el('cmmCommandProgressBtn').addEventListener('click', openCommandProgress);
  el('cmmCommandSettingsBtn').addEventListener('click', openCommandSettings);
  el('cmmCommandSettingsBack').addEventListener('click', openLibrary);
  el('cmmDefaultTimeoutSaveBtn').addEventListener('click', saveCommandTimeout);
  el('cmmProcessRefreshBtn').addEventListener('click', listProcesses);
  el('cmmProcessFilter').addEventListener('keydown', event => { if (event.key === 'Enter') { event.preventDefault(); listProcesses(); } });
  el('cmmProcessBack').addEventListener('click', openProcesses);
  el('cmmProcessInspectBtn').addEventListener('click', () => inspectProcess());
  el('cmmProcessStopBtn').addEventListener('click', () => reviewProcessStop(false));
  el('cmmProcessForceBtn').addEventListener('click', () => reviewProcessStop(true));
  el('cmmForceAcknowledge').addEventListener('change', renderHostAccess);
  el('cmmHostReviewBack').addEventListener('click', () => {
    preparedHost = null;
    if (selectedProcess) { showView('process'); renderHostAccess(); }
    else openLibrary();
  });
  el('cmmHostExecuteBtn').addEventListener('click', executeHost);
  el('cmmCommandStatusRefreshBtn').addEventListener('click', () => refreshHost());
  el('cmmExtendBtn').addEventListener('click', extendCommand);
  el('cmmCommandResultSelect').addEventListener('change', event => { selectedOperationId = event.target.value; renderCommandProgress(); });
  el('cmmFoldersRefreshBtn').addEventListener('click', () => refresh().catch(() => {}));
  el('cmmNewFolderBtn').addEventListener('click', startNewFolder);
  el('cmmFolderForm').addEventListener('submit', event => event.preventDefault());
  el('cmmFolderRequestBtn').addEventListener('click', requestFolder);
  el('cmmFolderBack').addEventListener('click', showFolders);
  el('cmmFolderReviewBack').addEventListener('click', showFolders);
  el('cmmFilesBack').addEventListener('click', showFolders);
  el('cmmFileRefreshBtn').addEventListener('click', () => listFiles());
  el('cmmFileUpBtn').addEventListener('click', () => listFiles(directory.split('/').slice(0, -1).join('/')));
  el('cmmFileSearch').addEventListener('input', event => { fileSearch = event.target.value.toLocaleLowerCase(); filterFiles(); });
  el('cmmFileOpenBtn').addEventListener('click', () => {
    const path = el('cmmFilePath').value.trim();
    if (path) readFile(path); else message('Enter a path relative to the authorized folder.', true);
  });
  el('cmmPreviewBack').addEventListener('click', backToFiles);
  el('cmmFileNewBtn').addEventListener('click', () => startEditor('write'));
  el('cmmDirNewBtn').addEventListener('click', () => startEditor('mkdir'));
  el('cmmEditCurrentBtn').addEventListener('click', () => startEditor('write', true));
  el('cmmDeleteCurrentBtn').addEventListener('click', () => prepareFile('delete'));
  el('cmmEditorContent').addEventListener('input', updateEditorSize);
  el('cmmEditorBack').addEventListener('click', () => {
    if (documentFile) { showView('filePreview'); render(); }
    else backToFiles();
  });
  el('cmmFilePrepareBtn').addEventListener('click', () => prepareFile());
  el('cmmFileReviewBack').addEventListener('click', showFolders);
  el('cmmFileDismissBtn').addEventListener('click', () => dismissFile());
  el('cmmFileApplyBtn').addEventListener('click', executeFile);
  el('cmmNewNetworkBtn').addEventListener('click', startNewNetwork);
  el('cmmNetworkRefreshBtn').addEventListener('click', () => refresh().catch(() => {}));
  el('cmmNetworkBack').addEventListener('click', openNetwork);
  el('cmmNetworkReviewBack').addEventListener('click', () => { networkReview = null; openNetwork(); });
  el('cmmNetworkRequestBtn').addEventListener('click', requestNetwork);
  el('cmmNetworkForm').addEventListener('submit', event => event.preventDefault());
  for (const prefix of ['cmmNetwork', 'cmmCommandNetwork']) {
    el(prefix + 'Mode').addEventListener('change', () => updateNetworkFields(prefix));
    el(prefix + 'Protocol').addEventListener('change', () => {
      const value = el(prefix + 'Protocol').value;
      if (value === 'https' || value === 'http') el(prefix + 'Port').value = value === 'https' ? '443' : '80';
    });
  }
  for (const prefix of ['cmmActivity', 'cmmDiagnostic']) {
    el(prefix + 'RefreshBtn').addEventListener('click', searchActivity);
    el(prefix + 'SearchBtn').addEventListener('click', searchActivity);
    el(prefix + 'Search').addEventListener('keydown', event => { if (event.key === 'Enter') { event.preventDefault(); searchActivity(); } });
    el(prefix + 'PreviousBtn').addEventListener('click', previousActivityPage);
    el(prefix + 'NextBtn').addEventListener('click', nextActivityPage);
    el(prefix + 'ExportBtn').addEventListener('click', exportActivityPage);
    el(prefix + 'SettingsBtn').addEventListener('click', openActivitySettings);
  }
  el('cmmOpenDiagnosticsBtn').addEventListener('click', () => showActivity('diagnostics'));
  el('cmmDiagnosticsBack').addEventListener('click', () => showActivity('activity'));
  el('cmmActivitySettingsBack').addEventListener('click', () => showActivity(activityKind));
  el('cmmActivitySettingsNext').addEventListener('click', nextActivitySettings);
  el('cmmActivitySettingsDefaults').addEventListener('click', () => { populateActivitySettings(defaultActivitySettings); message('Defaults restored in this form. Continue to the next step and save to apply them.'); });
  el('cmmDiagnosticSettingsBack').addEventListener('click', () => showView('activitySettings'));
  el('cmmDetailedDiagnostics').addEventListener('change', renderActivityAccess);
  el('cmmActivitySettingsSaveBtn').addEventListener('click', saveActivitySettings);
  el('computerManagementModal').addEventListener('click', event => { if (event.target === el('computerManagementModal')) close(); });
  el('computerManagementModal').addEventListener('keydown', event => {
    if (event.key === 'Escape') { event.preventDefault(); event.stopPropagation(); close(); return; }
    if (event.key !== 'Tab') return;
    const focusable = Array.from(el('computerManagementModal').querySelectorAll('button, input, select, textarea, summary, [tabindex="0"]')).filter(item => !item.disabled && !item.closest('[hidden]'));
    if (!focusable.length) return;
    const first = focusable[0], last = focusable[focusable.length - 1];
    if (event.shiftKey && doc.activeElement === first) { event.preventDefault(); last.focus(); }
    else if (!event.shiftKey && doc.activeElement === last) { event.preventDefault(); first.focus(); }
  });
  global.AgentGOCMM = { refresh, render, reset: invalidate, close, openLibrary, openFolders, openNetwork, openProcesses, openCommandProgress, showActivity, allowProjectTask };
  render();
  global.setInterval(() => {
    const current = ensureContext();
    if (current.project && (current.terminalOpen || view) && !loading && !saving) refresh({ silent: true }).catch(() => {});
    if (current.project && view === 'commandStatus' && !saving && !hostLoading) refreshHost({ silent: true }).catch(() => {});
  }, 5000);
})(window);
