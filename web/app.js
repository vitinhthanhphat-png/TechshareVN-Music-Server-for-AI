/* TechshareVN - Music Server for AI
 * Self-contained vanilla ES2020+ Web Admin UI & Media Player
 */
(() => {
  'use strict';

  const MAX_LOG_LINES = 500;
  const DASHBOARD_REFRESH_MS = 15000;
  const HEALTH_POLL_INTERVAL_MS = 2000;
  const HEALTH_POLL_MAX_ATTEMPTS = 60;

  const state = {
    configured: false,
    authenticated: false,
    appName: 'TechshareVN',
    version: '',
    activeTab: 'overview',
    dashboardTimer: null,
    eventSource: null,
    sseRetryCount: 0,
    logCount: 0,
    // Media player
    currentMedia: null, // { type: 'youtube'|'radio', id, title, channel, duration, live, url, source }
    playerMode: 'video', // 'video' | 'audio' | 'embed'
    playerQuality: '480',
    seekOffsetSec: 0,
    seekDragging: false,
    activeDurationSec: 0,
    volume: 1,
    muted: false,
    playQueue: [],
    queueIndex: -1,
    repeatMode: 'off', // 'off' | 'all' | 'one'
    shuffle: false,
    queueOpen: false,
    lastSearchQuery: '',
    ytResults: [],
    ytRelated: [],
    radioItems: [],
    radioLoaded: false,
    // Library & Media Hub
    libSubTab: 'music',
    musicItems: [],
    musicLoaded: false,
    musicQuery: '',
    videoItems: [],
    videoLoaded: false,
    videoQuery: '',
    renameTargetScope: 'music',
    // Downloader
    dlJobs: [],
    dlPollTimer: null,
    dlAutoTriggered: {},
    dlInspectData: null,
    dlModalInspect: null,
    dlModalSelectedQuality: '',
    // Playlists
    playlists: [],
    playlistsLoaded: false,
    activePlaylistId: '',
    plAddPendingTrack: null,
    // Cookies
    cookiesLoaded: false,
    // Updates
    updatesLoaded: false,
    currentAppVersion: '',
    // Settings
    settingsLoaded: false,
    customRadios: [],
    // Devices
    devicesLoaded: false,
    devicesTimer: null,
    devicesData: null,
    editKeyTargetId: null,
    editClientTargetIP: null,
    // Modals
    confirmResolve: null,
    renameTargetId: null,
  };

  /* -------------------------------------------------------------------------- */
  /* Utilities & Security Helpers                                               */
  /* -------------------------------------------------------------------------- */

  const $ = (id) => document.getElementById(id);

  function escapeHtml(value) {
    if (value === null || value === undefined) return '';
    return String(value)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function safeUrl(raw, allowRelative = true) {
    if (typeof raw !== 'string') return '';
    const trimmed = raw.trim();
    if (!trimmed) return '';
    if (allowRelative && trimmed.startsWith('/') && !trimmed.startsWith('//')) {
      return trimmed;
    }
    try {
      const parsed = new URL(trimmed, window.location.origin);
      if (parsed.protocol === 'http:' || parsed.protocol === 'https:') {
        return parsed.href;
      }
    } catch {
      return '';
    }
    return '';
  }

  function isValidYouTubeId(id) {
    return typeof id === 'string' && /^[A-Za-z0-9_-]{11}$/.test(id.trim());
  }

  function formatBytes(bytes) {
    const num = Number(bytes);
    if (!Number.isFinite(num) || num <= 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    let idx = 0;
    let val = num;
    while (val >= 1024 && idx < units.length - 1) {
      val /= 1024;
      idx++;
    }
    const decimals = idx === 0 ? 0 : val >= 100 ? 0 : val >= 10 ? 1 : 2;
    return `${val.toFixed(decimals)} ${units[idx]}`;
  }

  function formatUptime(seconds) {
    const s = Math.max(0, Math.floor(Number(seconds) || 0));
    const days = Math.floor(s / 86400);
    const hours = Math.floor((s % 86400) / 3600);
    const mins = Math.floor((s % 3600) / 60);
    const secs = s % 60;
    if (days > 0) return `${days}n ${hours}g ${mins}p`;
    if (hours > 0) return `${hours}g ${mins}p ${secs}s`;
    if (mins > 0) return `${mins}p ${secs}s`;
    return `${secs}s`;
  }

  function formatDuration(value) {
    if (value === null || value === undefined || value === '') return '';
    if (typeof value === 'string') {
      const trimmed = value.trim();
      if (!trimmed) return '';
      if (trimmed.includes(':')) return trimmed;
      const asNum = Number(trimmed);
      if (!Number.isFinite(asNum)) return trimmed;
      value = asNum;
    }
    const total = Math.max(0, Math.floor(Number(value) || 0));
    if (total === 0) return '';
    const h = Math.floor(total / 3600);
    const m = Math.floor((total % 3600) / 60);
    const s = total % 60;
    const pad = (n) => String(n).padStart(2, '0');
    return h > 0 ? `${h}:${pad(m)}:${pad(s)}` : `${m}:${pad(s)}`;
  }

  function parseDurationSeconds(value) {
    if (value === null || value === undefined || value === '') return 0;
    if (typeof value === 'number') {
      return Number.isFinite(value) && value > 0 ? Math.floor(value) : 0;
    }
    const trimmed = String(value).trim();
    if (!trimmed) return 0;
    if (trimmed.includes(':')) {
      const parts = trimmed.split(':').map((p) => Number(p.trim()));
      if (parts.some((p) => !Number.isFinite(p) || p < 0)) return 0;
      if (parts.length === 2) return Math.floor(parts[0] * 60 + parts[1]);
      if (parts.length === 3) return Math.floor(parts[0] * 3600 + parts[1] * 60 + parts[2]);
      return 0;
    }
    const num = Number(trimmed);
    return Number.isFinite(num) && num > 0 ? Math.floor(num) : 0;
  }

  function formatTimeClock(sec) {
    const total = Math.max(0, Math.floor(Number(sec) || 0));
    const h = Math.floor(total / 3600);
    const m = Math.floor((total % 3600) / 60);
    const s = total % 60;
    const pad = (n) => String(n).padStart(2, '0');
    return h > 0 ? `${h}:${pad(m)}:${pad(s)}` : `${m}:${pad(s)}`;
  }

  function formatDateTime(value) {
    if (!value) return '--';
    let date;
    if (typeof value === 'number') {
      // Handle seconds vs milliseconds
      date = new Date(value < 1e12 ? value * 1000 : value);
    } else if (typeof value === 'string') {
      const trimmed = value.trim();
      if (!trimmed) return '--';
      if (/^\d+$/.test(trimmed)) {
        const num = Number(trimmed);
        date = new Date(num < 1e12 ? num * 1000 : num);
      } else {
        date = new Date(trimmed);
      }
    } else {
      return '--';
    }
    if (Number.isNaN(date.getTime())) return String(value);
    try {
      return date.toLocaleString('vi-VN', {
        year: 'numeric',
        month: '2-digit',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
      });
    } catch {
      return date.toISOString();
    }
  }

  function formatTimeOnly(value) {
    if (!value) {
      return new Date().toLocaleTimeString('vi-VN', { hour12: false });
    }
    const date = typeof value === 'number'
      ? new Date(value < 1e12 ? value * 1000 : value)
      : new Date(value);
    if (Number.isNaN(date.getTime())) return String(value);
    try {
      return date.toLocaleTimeString('vi-VN', { hour12: false });
    } catch {
      return String(value);
    }
  }

  function showToast(message, type = 'info', durationMs = 3800) {
    const container = $('toast-container');
    if (!container) return;
    const toast = document.createElement('div');
    toast.className = `toast toast--${type}`;

    const msgEl = document.createElement('div');
    msgEl.className = 'toast-msg';
    msgEl.textContent = String(message || '');

    const closeBtn = document.createElement('button');
    closeBtn.type = 'button';
    closeBtn.className = 'toast-close';
    closeBtn.setAttribute('aria-label', 'Đóng thông báo');
    closeBtn.textContent = '×';

    const remove = () => {
      if (toast.parentNode) toast.parentNode.removeChild(toast);
    };
    closeBtn.addEventListener('click', remove);

    toast.appendChild(msgEl);
    toast.appendChild(closeBtn);
    container.appendChild(toast);

    if (durationMs > 0) {
      window.setTimeout(remove, durationMs);
    }
  }

  function setAlert(el, message, type = 'info') {
    if (!el) return;
    if (!message) {
      el.className = 'alert hidden';
      el.textContent = '';
      return;
    }
    el.className = `alert alert--${type}`;
    el.textContent = String(message);
  }

  function setButtonLoading(btn, isLoading, loadingText) {
    if (!btn) return;
    if (isLoading) {
      if (!btn.dataset.origHtml) {
        btn.dataset.origHtml = btn.innerHTML;
      }
      btn.disabled = true;
      btn.innerHTML = `<span class="spinner spinner--sm" aria-hidden="true"></span><span>${escapeHtml(loadingText || 'Đang xử lý...')}</span>`;
    } else {
      btn.disabled = false;
      if (btn.dataset.origHtml) {
        btn.innerHTML = btn.dataset.origHtml;
        delete btn.dataset.origHtml;
      }
    }
  }

  async function copyToClipboard(text) {
    if (!text) return false;
    if (navigator.clipboard && window.isSecureContext) {
      try {
        await navigator.clipboard.writeText(text);
        return true;
      } catch {
        // Fallback below
      }
    }
    // Fallback for HTTP LAN access
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.setAttribute('readonly', '');
    ta.style.position = 'fixed';
    ta.style.top = '-9999px';
    ta.style.left = '-9999px';
    document.body.appendChild(ta);
    ta.select();
    let ok = false;
    try {
      ok = document.execCommand('copy');
    } catch {
      ok = false;
    }
    document.body.removeChild(ta);
    return ok;
  }

  /* -------------------------------------------------------------------------- */
  /* Modals                                                                     */
  /* -------------------------------------------------------------------------- */

  function confirmDialog({ title = 'Xác nhận thao tác', message = '', okText = 'Xác nhận', okClass = 'btn--danger' }) {
    return new Promise((resolve) => {
      const modal = $('confirm-modal');
      const titleEl = $('confirm-modal-title');
      const msgEl = $('confirm-modal-message');
      const okBtn = $('confirm-modal-ok');
      const cancelBtn = $('confirm-modal-cancel');

      titleEl.textContent = title;
      msgEl.textContent = message;
      okBtn.textContent = okText;
      okBtn.className = `btn ${okClass}`;
      modal.classList.remove('hidden');

      state.confirmResolve = (val) => {
        modal.classList.add('hidden');
        state.confirmResolve = null;
        resolve(val);
      };

      okBtn.focus();
    });
  }

  function openRenameModal(id, currentName, scope = 'music') {
    state.renameTargetId = id;
    state.renameTargetScope = scope;
    const modal = $('rename-modal');
    const titleEl = $('rename-modal-title');
    if (titleEl) titleEl.textContent = scope === 'video' ? 'Đổi tên video' : 'Đổi tên bài hát';
    const input = $('rename-input');
    input.value = currentName || '';
    modal.classList.remove('hidden');
    window.setTimeout(() => {
      input.focus();
      input.select();
    }, 30);
  }

  function closeRenameModal() {
    $('rename-modal').classList.add('hidden');
    state.renameTargetId = null;
  }

  function bindModals() {
    $('confirm-modal-ok').addEventListener('click', () => {
      if (state.confirmResolve) state.confirmResolve(true);
    });
    $('confirm-modal-cancel').addEventListener('click', () => {
      if (state.confirmResolve) state.confirmResolve(false);
    });
    $('confirm-modal').addEventListener('click', (e) => {
      if (e.target === e.currentTarget && state.confirmResolve) {
        state.confirmResolve(false);
      }
    });

    $('rename-modal-cancel').addEventListener('click', closeRenameModal);
    $('rename-modal').addEventListener('click', (e) => {
      if (e.target === e.currentTarget) closeRenameModal();
    });
    $('rename-modal-form').addEventListener('submit', async (e) => {
      e.preventDefault();
      const id = state.renameTargetId;
      const newName = $('rename-input').value.trim();
      if (!id || !newName) {
        showToast('Vui lòng nhập tên bài hát hợp lệ.', 'warning');
        return;
      }
      const submitBtn = e.currentTarget.querySelector('button[type="submit"]');
      setButtonLoading(submitBtn, true, 'Đang lưu...');
      try {
        const isVideo = state.renameTargetScope === 'video';
        await apiJson(isVideo ? '/api/admin/videos/rename' : '/api/admin/music/rename', {
          method: 'POST',
          body: { id, new_name: newName },
        });
        showToast(isVideo ? 'Đã đổi tên video thành công.' : 'Đã đổi tên bài hát thành công.', 'success');
        closeRenameModal();
        if (isVideo) {
          loadVideoLibrary(state.videoQuery);
        } else {
          loadMusicLibrary(state.musicQuery);
        }
      } catch (err) {
        showToast(`Đổi tên thất bại: ${err.message}`, 'error');
      } finally {
        setButtonLoading(submitBtn, false);
      }
    });

    document.addEventListener('keydown', (e) => {
      if (e.key === 'Escape') {
        if (state.confirmResolve) {
          state.confirmResolve(false);
        } else if (!$('rename-modal').classList.contains('hidden')) {
          closeRenameModal();
        }
      }
    });
  }

  /* -------------------------------------------------------------------------- */
  /* Fetch API Wrapper                                                          */
  /* -------------------------------------------------------------------------- */

  async function apiJson(path, options = {}) {
    const fetchOpts = {
      method: options.method || 'GET',
      credentials: 'same-origin',
      headers: { ...(options.headers || {}) },
    };

    if (options.body !== undefined) {
      if (options.body instanceof FormData) {
        fetchOpts.body = options.body;
      } else {
        fetchOpts.headers['Content-Type'] = 'application/json';
        fetchOpts.body = JSON.stringify(options.body);
      }
    }

    const res = await fetch(path, fetchOpts);

    if (res.status === 401 && !options.ignoreAuthRedirect) {
      handleUnauthorized();
      throw new Error('Phiên đăng nhập đã hết hạn.');
    }

    let data = null;
    const text = await res.text();
    if (text) {
      try {
        data = JSON.parse(text);
      } catch {
        data = { raw: text };
      }
    }

    if (!res.ok) {
      const msg = (data && (data.error || data.message || data.detail)) || `Lỗi HTTP ${res.status}`;
      const err = new Error(String(msg));
      err.status = res.status;
      err.data = data;
      throw err;
    }

    return data;
  }

  function handleUnauthorized() {
    if (!state.authenticated && !$('auth-screen').classList.contains('hidden')) {
      return;
    }
    state.authenticated = false;
    teardownSession();
    showAuthScreen(false, 'Phiên đăng nhập đã hết hạn. Vui lòng đăng nhập lại.');
  }

  function teardownSession() {
    stopMediaPlayer();
    stopLibraryPreview();
    stopDashboardTimer();
    stopDevicesTimer();
    disconnectLogSSE();
  }

  /* -------------------------------------------------------------------------- */
  /* Auth & Boot                                                                */
  /* -------------------------------------------------------------------------- */

  function updateBranding() {
    const name = state.appName || 'TechshareVN';
    const ver = state.version ? (String(state.version).startsWith('v') ? state.version : `v${state.version}`) : '';
    document.title = `${name} - Music Server for AI`;
    $('auth-app-name').textContent = name;
    $('auth-version').textContent = ver;
    $('auth-version').classList.toggle('hidden', !ver);
    $('sidebar-app-name').textContent = name;
    $('mobile-app-name').textContent = name;
    $('sidebar-version').textContent = ver;
  }

  function showAuthScreen(isSetup, errorMsg = '') {
    state.configured = !isSetup;
    $('boot-screen').classList.add('hidden');
    $('app-shell').classList.add('hidden');
    $('auth-screen').classList.remove('hidden');

    const heading = $('auth-heading');
    const desc = $('auth-desc');
    const pwLabel = $('auth-password-label');
    const pwInput = $('auth-password');
    const confirmGroup = $('auth-confirm-group');
    const confirmInput = $('auth-password-confirm');
    const submitLabel = $('auth-submit-btn').querySelector('.btn-label');

    pwInput.value = '';
    confirmInput.value = '';

    if (isSetup) {
      heading.textContent = 'Thiết lập mật khẩu quản trị';
      desc.textContent = 'Lần đầu khởi chạy! Hãy tạo mật khẩu quản trị (tối thiểu 6 ký tự) để bảo vệ máy chủ.';
      pwLabel.textContent = 'Mật khẩu mới';
      pwInput.placeholder = 'Tối thiểu 6 ký tự...';
      pwInput.autocomplete = 'new-password';
      confirmGroup.classList.remove('hidden');
      confirmInput.required = true;
      submitLabel.textContent = 'Tạo mật khẩu & Bắt đầu';
    } else {
      heading.textContent = 'Đăng nhập quản trị';
      desc.textContent = 'Nhập mật khẩu quản trị để truy cập bảng điều khiển.';
      pwLabel.textContent = 'Mật khẩu quản trị';
      pwInput.placeholder = 'Nhập mật khẩu...';
      pwInput.autocomplete = 'current-password';
      confirmGroup.classList.add('hidden');
      confirmInput.required = false;
      submitLabel.textContent = 'Đăng nhập';
    }

    setAlert($('auth-error'), errorMsg, 'danger');
    window.setTimeout(() => pwInput.focus(), 40);
  }

  function showAppShell() {
    $('boot-screen').classList.add('hidden');
    $('auth-screen').classList.add('hidden');
    $('app-shell').classList.remove('hidden');

    switchTab(state.activeTab || 'overview');
    loadDashboard();
    startDashboardTimer();
    connectLogSSE();
  }

  async function initAuth() {
    try {
      const status = await apiJson('/api/admin/auth/status', { ignoreAuthRedirect: true });
      state.configured = Boolean(status && status.configured);
      state.authenticated = Boolean(status && status.authenticated);
      if (status && status.app_name) state.appName = status.app_name;
      if (status && status.version) {
        state.version = status.version;
        state.currentAppVersion = status.version;
      }
      updateBranding();

      if (!state.configured) {
        showAuthScreen(true);
      } else if (!state.authenticated) {
        showAuthScreen(false);
      } else {
        showAppShell();
      }
    } catch (err) {
      $('boot-screen').classList.add('hidden');
      showAuthScreen(false, `Không thể kết nối máy chủ: ${err.message}`);
    }
  }

  function bindAuth() {
    $('auth-form').addEventListener('submit', async (e) => {
      e.preventDefault();
      setAlert($('auth-error'), '');
      const password = $('auth-password').value;
      const confirm = $('auth-password-confirm').value;
      const submitBtn = $('auth-submit-btn');

      if (!password) {
        setAlert($('auth-error'), 'Vui lòng nhập mật khẩu.', 'danger');
        return;
      }

      const isSetup = !state.configured;
      if (isSetup) {
        if (password.length < 6) {
          setAlert($('auth-error'), 'Mật khẩu phải có tối thiểu 6 ký tự.', 'danger');
          return;
        }
        if (password !== confirm) {
          setAlert($('auth-error'), 'Mật khẩu xác nhận không khớp.', 'danger');
          return;
        }
      }

      setButtonLoading(submitBtn, true, isSetup ? 'Đang thiết lập...' : 'Đang đăng nhập...');
      try {
        const endpoint = isSetup ? '/api/admin/auth/setup' : '/api/admin/auth/login';
        await apiJson(endpoint, {
          method: 'POST',
          body: { password },
          ignoreAuthRedirect: true,
        });
        state.configured = true;
        state.authenticated = true;
        showToast(isSetup ? 'Thiết lập mật khẩu thành công!' : 'Đăng nhập thành công!', 'success');
        showAppShell();
      } catch (err) {
        setAlert($('auth-error'), err.message || 'Thao tác thất bại.', 'danger');
      } finally {
        setButtonLoading(submitBtn, false);
      }
    });

    const handleLogout = async () => {
      try {
        await apiJson('/api/admin/auth/logout', { method: 'POST', ignoreAuthRedirect: true });
      } catch {
        // Proceed with local logout regardless
      }
      state.authenticated = false;
      state.musicLoaded = false;
      state.cookiesLoaded = false;
      state.updatesLoaded = false;
      state.settingsLoaded = false;
      state.radioLoaded = false;
      state.devicesLoaded = false;
      state.devicesData = null;
      teardownSession();
      showToast('Đã đăng xuất.', 'info');
      showAuthScreen(false);
    };

    $('logout-btn').addEventListener('click', handleLogout);
    $('mobile-logout-btn').addEventListener('click', handleLogout);
  }

  /* -------------------------------------------------------------------------- */
  /* Navigation                                                                 */
  /* -------------------------------------------------------------------------- */

  function switchTab(tabName) {
    const valid = ['overview', 'devices', 'youtube', 'library', 'playlists', 'cookies', 'updates', 'settings'];
    if (!valid.includes(tabName)) tabName = 'overview';
    state.activeTab = tabName;

    document.querySelectorAll('.nav-item').forEach((btn) => {
      const isActive = btn.dataset.tab === tabName;
      btn.classList.toggle('active', isActive);
      btn.setAttribute('aria-selected', isActive ? 'true' : 'false');
    });
    document.querySelectorAll('.nav-pill').forEach((btn) => {
      btn.classList.toggle('active', btn.dataset.tab === tabName);
    });
    document.querySelectorAll('.tab-panel').forEach((panel) => {
      panel.classList.toggle('active', panel.id === `panel-${tabName}`);
    });

    if (tabName === 'devices') {
      startDevicesTimer();
      loadDevices();
    } else {
      stopDevicesTimer();
    }

    // Lazy-load data when tab opens
    if (tabName === 'overview') {
      loadDashboard();
    } else if (tabName === 'youtube') {
      if (!state.radioLoaded) loadRadios('');
    } else if (tabName === 'library') {
      if (state.libSubTab === 'video') {
        loadDownloadJobs();
        if (!state.videoLoaded) loadVideoLibrary(state.videoQuery);
      } else if (!state.musicLoaded) {
        loadMusicLibrary(state.musicQuery);
      }
    } else if (tabName === 'playlists') {
      loadPlaylists();
    } else if (tabName === 'cookies') {
      if (!state.cookiesLoaded) loadCookiesStatus();
    } else if (tabName === 'updates') {
      if (!state.updatesLoaded) loadUpdatesStatus();
    } else if (tabName === 'settings') {
      if (!state.settingsLoaded) loadSettings();
    }
  }

  function bindNavigation() {
    document.querySelectorAll('[data-tab]').forEach((btn) => {
      btn.addEventListener('click', () => switchTab(btn.dataset.tab));
    });

    // Global password visibility toggle
    document.addEventListener('click', (e) => {
      const toggleBtn = e.target.closest('[data-toggle-password]');
      if (toggleBtn) {
        const target = $(toggleBtn.dataset.togglePassword);
        if (target) {
          target.type = target.type === 'password' ? 'text' : 'password';
        }
        return;
      }

      const copyBtn = e.target.closest('[data-copy-target]');
      if (copyBtn) {
        const target = $(copyBtn.dataset.copyTarget);
        const val = target ? (target.value !== undefined ? target.value : target.textContent) : '';
        if (!val || val === '--') {
          showToast('Không có nội dung để sao chép.', 'warning');
          return;
        }
        copyToClipboard(val).then((ok) => {
          showToast(ok ? 'Đã sao chép vào bộ nhớ tạm!' : 'Không thể sao chép tự động, vui lòng copy thủ công.', ok ? 'success' : 'warning');
        });
      }
    });
  }

  /* -------------------------------------------------------------------------- */
  /* Tab 1: Overview Dashboard & Live SSE Logs                                  */
  /* -------------------------------------------------------------------------- */

  function startDashboardTimer() {
    stopDashboardTimer();
    state.dashboardTimer = window.setInterval(() => {
      if (state.authenticated && state.activeTab === 'overview') {
        loadDashboard({ silent: true });
      }
    }, DASHBOARD_REFRESH_MS);
  }

  function stopDashboardTimer() {
    if (state.dashboardTimer) {
      window.clearInterval(state.dashboardTimer);
      state.dashboardTimer = null;
    }
  }

  async function loadDashboard({ silent = false } = {}) {
    try {
      const d = await apiJson('/api/admin/dashboard');
      if (!d) return;

      if (d.app_name) state.appName = d.app_name;
      if (d.version) {
        state.version = d.version;
        state.currentAppVersion = d.version;
      }
      updateBranding();

      $('kpi-app-version').textContent = d.version ? (String(d.version).startsWith('v') ? d.version : `v${d.version}`) : '--';
      const metaParts = [];
      if (d.arch) metaParts.push(d.arch);
      if (d.go_version) metaParts.push(d.go_version);
      $('kpi-app-meta').textContent = metaParts.join(' · ') || 'Máy chủ Go';

      $('kpi-ytdlp-version').textContent = d.ytdlp_version || 'Chưa rõ';
      $('kpi-ytdlp-meta').textContent = d.github_repo ? `Repo: ${d.github_repo}` : 'Trích xuất YouTube';

      const depsEl = $('kpi-deps-status');
      const potLabel = d.pot_ok ? (d.pot_version ? `POT: OK v${d.pot_version}` : 'POT: OK') : 'POT: Chưa bật';
      depsEl.innerHTML =
        `<span class="badge ${d.ffmpeg_ok ? 'badge--success' : 'badge--danger'}">ffmpeg: ${d.ffmpeg_ok ? 'OK' : 'Thiếu'}</span>` +
        `<span class="badge ${d.deno_ok ? 'badge--success' : 'badge--warning'}">deno: ${d.deno_ok ? 'OK' : 'Thiếu'}</span>` +
        `<span class="badge ${d.pot_ok ? 'badge--success' : 'badge--warning'}">${escapeHtml(potLabel)}</span>`;
      $('kpi-deps-meta').textContent = d.ffmpeg_ok
        ? 'Sẵn sàng chuyển mã MP3/MP4'
        : 'Cần cài đặt ffmpeg để phát audio/video';

      const cookiesEl = $('kpi-cookies-status');
      cookiesEl.innerHTML = d.cookies_active
        ? '<span class="badge badge--success">Đã nạp</span>'
        : '<span class="badge badge--warning">Chưa nạp</span>';
      $('kpi-cookies-meta').textContent = d.cookies_active
        ? 'Đang hỗ trợ xác thực YouTube'
        : (d.pot_ok ? 'Không bắt buộc (PO Token đang hoạt động)' : 'Nên nạp để tránh bị chặn bot');

      const activeDevicesCount = Number(d.active_devices) || 0;
      const pendingDevicesCount = Number(d.pending_devices) || 0;
      const devBadge = $('nav-devices-badge');
      if (devBadge) {
        if (pendingDevicesCount > 0) {
          devBadge.textContent = `${pendingDevicesCount}!`;
          devBadge.className = 'badge badge--warning';
        } else if (activeDevicesCount > 0) {
          devBadge.textContent = String(activeDevicesCount);
          devBadge.className = 'badge badge--accent';
        } else {
          devBadge.classList.add('hidden');
        }
      }

      const alloc = Number(d.mem_alloc_mb);
      const sys = Number(d.mem_sys_mb);
      $('kpi-ram').textContent = Number.isFinite(alloc) ? `${alloc.toFixed(1)} MB` : '--';
      $('kpi-ram-meta').textContent = `Sys: ${Number.isFinite(sys) ? sys.toFixed(1) : '--'} MB · Uptime: ${formatUptime(d.uptime_sec)}`;

      const active = Number(d.active_streams) || 0;
      const maxS = Number(d.max_streams) || 0;
      $('kpi-streams').textContent = `${active} / ${maxS}`;

      const musicCount = Number(d.music_count) || 0;
      const videoCount = Number(d.video_count) || 0;
      $('kpi-music-count').textContent = videoCount > 0 ? `${musicCount} bài · ${videoCount} video` : `${musicCount} bài`;
      $('kpi-music-bytes').textContent = `Dung lượng: ${formatBytes((Number(d.music_bytes) || 0) + (Number(d.video_bytes) || 0))}`;
      const dlBadge = $('nav-dl-badge');
      if (dlBadge) {
        const activeDl = Number(d.active_downloads) || 0;
        dlBadge.textContent = String(activeDl);
        dlBadge.classList.toggle('hidden', activeDl <= 0);
      }

      $('conn-lan-url').value = d.lan_url || window.location.origin;
      $('conn-ext-url').value = d.external_url_template || '--';

      const lanBadge = $('conn-lan-badge');
      if (d.require_key_on_lan) {
        lanBadge.className = 'badge badge--warning';
        lanBadge.textContent = 'LAN yêu cầu key';
      } else {
        lanBadge.className = 'badge badge--success';
        lanBadge.textContent = 'LAN không cần key';
      }
    } catch (err) {
      if (!silent && err.status !== 401) {
        showToast(`Không thể tải tổng quan: ${err.message}`, 'error');
      }
    }
  }

  function updateSseBadge(statusText, tone) {
    const badge = $('log-sse-badge');
    const mini = $('sse-mini-status');
    const miniLabel = mini ? mini.querySelector('.status-label') : null;

    if (badge) {
      badge.className = `badge badge--${tone === 'ok' ? 'success' : tone === 'warn' ? 'warning' : tone === 'danger' ? 'danger' : 'neutral'}`;
      badge.textContent = statusText;
    }
    if (mini && miniLabel) {
      mini.className = `status-pill status-pill--${tone === 'ok' ? 'ok' : tone === 'warn' ? 'warn' : tone === 'danger' ? 'danger' : 'muted'}`;
      miniLabel.textContent = `Log: ${statusText}`;
    }
  }

  function appendLogEntry(entry) {
    const consoleEl = $('log-console');
    if (!consoleEl) return;

    const empty = consoleEl.querySelector('.log-empty');
    if (empty) empty.remove();

    const ts = formatTimeOnly(entry.ts);
    const level = String(entry.level || 'INFO').toUpperCase().replace(/[^A-Z]/g, '') || 'INFO';
    const msg = entry.msg !== undefined ? String(entry.msg) : '';

    const line = document.createElement('div');
    line.className = 'log-line';

    const tsEl = document.createElement('span');
    tsEl.className = 'log-ts';
    tsEl.textContent = ts;

    const lvlEl = document.createElement('span');
    lvlEl.className = `log-lvl log-lvl--${level}`;
    lvlEl.textContent = level;

    const msgEl = document.createElement('span');
    msgEl.className = 'log-msg';
    msgEl.textContent = msg;

    line.appendChild(tsEl);
    line.appendChild(lvlEl);
    line.appendChild(msgEl);
    consoleEl.appendChild(line);

    state.logCount++;
    while (consoleEl.children.length > MAX_LOG_LINES) {
      consoleEl.removeChild(consoleEl.firstChild);
    }

    if ($('log-autoscroll').checked) {
      consoleEl.scrollTop = consoleEl.scrollHeight;
    }
  }

  function connectLogSSE() {
    disconnectLogSSE();
    if (!state.authenticated || typeof EventSource === 'undefined') return;

    updateSseBadge('Đang kết nối...', 'neutral');
    const es = new EventSource('/api/admin/logs', { withCredentials: true });
    state.eventSource = es;

    es.onopen = () => {
      state.sseRetryCount = 0;
      updateSseBadge('Đã kết nối', 'ok');
    };

    es.onmessage = (event) => {
      if (!event || !event.data) return;
      try {
        const parsed = JSON.parse(event.data);
        if (parsed && typeof parsed === 'object') {
          appendLogEntry(parsed);
        } else {
          appendLogEntry({ ts: Date.now(), level: 'INFO', msg: String(event.data) });
        }
      } catch {
        appendLogEntry({ ts: Date.now(), level: 'INFO', msg: String(event.data) });
      }
    };

    es.onerror = () => {
      state.sseRetryCount++;
      if (state.sseRetryCount > 4) {
        updateSseBadge('Mất kết nối', 'danger');
      } else {
        updateSseBadge('Đang kết nối lại...', 'warn');
      }
    };
  }

  function disconnectLogSSE() {
    if (state.eventSource) {
      try {
        state.eventSource.close();
      } catch {
        // ignore
      }
      state.eventSource = null;
    }
    updateSseBadge('Ngắt kết nối', 'muted');
  }

  function bindOverview() {
    $('btn-refresh-dashboard').addEventListener('click', () => {
      loadDashboard();
      showToast('Đã làm mới thông số hệ thống.', 'info', 2000);
    });
    $('btn-clear-logs').addEventListener('click', () => {
      const consoleEl = $('log-console');
      consoleEl.innerHTML = '<div class="log-empty">Đã xóa hiển thị nhật ký. Đang chờ dòng mới...</div>';
      state.logCount = 0;
    });
  }

  /* -------------------------------------------------------------------------- */
  /* Tab 2: YouTube, Video Player & Radio                                       */
  /* -------------------------------------------------------------------------- */

  function getActiveMediaEl() {
    if (state.playerMode === 'video') return $('player-video');
    if (state.playerMode === 'audio') return $('player-audio');
    return null;
  }

  function setPlayerLoading(loading, text = 'Đang tải luồng...') {
    const overlay = $('player-video-loading');
    const label = $('player-video-loading-text');
    if (label && text) label.textContent = text;
    if (overlay) {
      overlay.classList.toggle('hidden', !loading || state.playerMode !== 'video');
    }
    const hint = $('player-audio-hint');
    if (hint && state.playerMode === 'audio' && state.currentMedia) {
      if (loading) {
        hint.textContent = text;
      } else if (state.currentMedia.type === 'radio') {
        hint.textContent = `Đang phát trực tiếp đài Radio qua máy chủ (${state.currentMedia.source || 'Stream'}).`;
      } else {
        hint.textContent = 'Đang phát luồng âm thanh MP3 chuyển mã qua máy chủ.';
      }
    }
  }

  function syncVolumeUI() {
    const volSlider = $('player-volume');
    const volIcon = $('player-vol-icon');
    const mutedIcon = $('player-muted-icon');
    const effective = state.muted ? 0 : state.volume;
    if (volSlider) {
      volSlider.value = String(effective);
      volSlider.style.setProperty('--seek-pct', `${Math.round(effective * 100)}%`);
    }
    const isMuted = effective <= 0.001;
    if (volIcon) volIcon.classList.toggle('hidden', isMuted);
    if (mutedIcon) mutedIcon.classList.toggle('hidden', !isMuted);
  }

  function syncTimelineUI() {
    const el = getActiveMediaEl();
    const curEl = $('player-time-current');
    const totEl = $('player-time-total');
    const seekEl = $('player-seek');
    const playIcon = $('player-play-icon');
    const pauseIcon = $('player-pause-icon');
    const viz = $('player-audio-visualizer');

    const playing = Boolean(el && !el.paused && !el.ended);
    if (playIcon) playIcon.classList.toggle('hidden', playing);
    if (pauseIcon) pauseIcon.classList.toggle('hidden', !playing);
    if (viz) viz.classList.toggle('paused', !playing || state.playerMode !== 'audio');

    if (!curEl || !totEl || !seekEl) return;

    const item = state.currentMedia;
    const isLive = Boolean(!item || item.live || item.type === 'radio');
    const pos = el ? Math.max(0, state.seekOffsetSec + (Number.isFinite(el.currentTime) ? el.currentTime : 0)) : state.seekOffsetSec;
    const total = isLive ? 0 : state.activeDurationSec;

    if (!state.seekDragging) {
      curEl.textContent = formatTimeClock(pos);
    }

    if (total > 0) {
      totEl.textContent = formatTimeClock(total);
      seekEl.disabled = false;
      seekEl.max = String(total);
      if (!state.seekDragging) {
        const clamped = Math.min(total, Math.floor(pos));
        seekEl.value = String(clamped);
        const pct = Math.min(100, Math.max(0, (clamped / total) * 100));
        seekEl.style.setProperty('--seek-pct', `${pct}%`);
      }
    } else {
      totEl.textContent = isLive ? 'LIVE' : '--:--';
      seekEl.disabled = true;
      seekEl.max = '100';
      seekEl.value = isLive ? '100' : '0';
      seekEl.style.setProperty('--seek-pct', isLive ? '100%' : '0%');
    }
  }

  function loadStreamAt(offsetSec) {
    const item = state.currentMedia;
    if (!item) return;
    const safeOffset = (item.live || item.type === 'radio') ? 0 : Math.max(0, Math.floor(Number(offsetSec) || 0));
    state.seekOffsetSec = safeOffset;
    state.seekDragging = false;

    const tParam = safeOffset > 0 ? `&t=${encodeURIComponent(safeOffset)}` : '';
    const loadMsg = safeOffset > 0 ? `Đang tua tới ${formatTimeClock(safeOffset)}...` : 'Đang tải luồng...';

    const el = getActiveMediaEl();
    if (!el) return;
    el.volume = state.volume;
    el.muted = state.muted;

    if (state.playerMode === 'video' && item.type === 'youtube') {
      const q = encodeURIComponent(state.playerQuality || '480');
      el.src = `/stream.mp4?id=${encodeURIComponent(item.id)}&q=${q}${tParam}`;
    } else if (state.playerMode === 'video' && item.type === 'library_video') {
      el.src = `/api/admin/videos/stream?f=${encodeURIComponent(item.id)}`;
    } else if (state.playerMode === 'audio') {
      if (item.type === 'radio') {
        el.src = `/stream.mp3?url=${encodeURIComponent(item.url)}`;
      } else if (item.type === 'library_audio') {
        el.src = `/library/stream?f=${encodeURIComponent(item.id)}`;
      } else {
        el.src = `/stream.mp3?id=${encodeURIComponent(item.id)}${tParam}`;
      }
    }

    setPlayerLoading(true, loadMsg);
    syncTimelineUI();
    try { el.load(); } catch {}
    el.play().catch(() => {});
  }

  function clearMediaElements() {
    const video = $('player-video');
    const audio = $('player-audio');
    const embedSlot = $('player-embed-slot');

    if (video) {
      try { video.pause(); } catch {}
      video.removeAttribute('src');
      try { video.load(); } catch {}
    }
    if (audio) {
      try { audio.pause(); } catch {}
      audio.removeAttribute('src');
      try { audio.load(); } catch {}
    }
    if (embedSlot) {
      embedSlot.innerHTML = '';
    }
    setPlayerLoading(false);
  }

  function stopMediaPlayer() {
    clearMediaElements();
    state.currentMedia = null;
    state.seekOffsetSec = 0;
    state.activeDurationSec = 0;
    state.seekDragging = false;
    $('player-transport')?.classList.add('hidden');
    $('media-player-card').classList.add('hidden');
  }

  function renderActivePlayer(initialOffset = 0) {
    const item = state.currentMedia;
    if (!item) {
      stopMediaPlayer();
      return;
    }

    // Pause inline library preview so two streams don't overlap
    stopLibraryPreview();

    const card = $('media-player-card');
    card.classList.remove('hidden');

    $('player-title').textContent = item.title || 'Không rõ tiêu đề';
    $('player-channel').textContent = item.channel || item.source || '';

    const srcBadge = $('player-source-badge');
    const liveBadge = $('player-live-badge');
    const durBadge = $('player-duration-badge');

    if (item.type === 'radio') {
      srcBadge.textContent = item.source ? `Radio · ${item.source}` : 'Radio trực tuyến';
      srcBadge.className = 'badge badge--warning';
      liveBadge.classList.remove('hidden');
      durBadge.classList.add('hidden');
      state.playerMode = 'audio';
      state.activeDurationSec = 0;
    } else if (item.type === 'library_audio') {
      srcBadge.textContent = 'Nhạc offline';
      srcBadge.className = 'badge badge--success';
      liveBadge.classList.add('hidden');
      const durText = formatDuration(item.duration);
      durBadge.textContent = durText;
      durBadge.classList.toggle('hidden', !durText);
      state.playerMode = 'audio';
      state.activeDurationSec = parseDurationSeconds(item.duration);
    } else if (item.type === 'library_video') {
      srcBadge.textContent = 'Video offline';
      srcBadge.className = 'badge badge--success';
      liveBadge.classList.add('hidden');
      const durText = formatDuration(item.duration);
      durBadge.textContent = durText;
      durBadge.classList.toggle('hidden', !durText);
      state.playerMode = 'video';
      state.activeDurationSec = parseDurationSeconds(item.duration);
    } else {
      srcBadge.textContent = 'YouTube';
      srcBadge.className = 'badge badge--accent';
      liveBadge.classList.toggle('hidden', !item.live);
      const durText = formatDuration(item.duration);
      durBadge.textContent = durText;
      durBadge.classList.toggle('hidden', !durText || Boolean(item.live));
      state.activeDurationSec = item.live ? 0 : parseDurationSeconds(item.duration);
    }

    // Mode buttons availability
    document.querySelectorAll('[data-player-mode]').forEach((btn) => {
      const m = btn.dataset.playerMode;
      const disabled =
        (item.type === 'radio' && m !== 'audio') ||
        (item.type === 'library_audio' && m !== 'audio') ||
        (item.type === 'library_video' && m !== 'video');
      btn.disabled = disabled;
      btn.classList.toggle('active', m === state.playerMode);
    });

    $('player-quality-wrap').classList.toggle('hidden', state.playerMode !== 'video' || item.type !== 'youtube');

    // Clear previous streams immediately before loading the new one
    clearMediaElements();

    const videoWrap = $('player-video-wrap');
    const audioWrap = $('player-audio-wrap');
    const embedWrap = $('player-embed-wrap');
    const transport = $('player-transport');
    const fsBtn = $('player-fullscreen-btn');
    videoWrap.classList.add('hidden');
    audioWrap.classList.add('hidden');
    embedWrap.classList.add('hidden');

    if (state.playerMode === 'video' && (item.type === 'youtube' || item.type === 'library_video')) {
      videoWrap.classList.remove('hidden');
      transport.classList.remove('hidden');
      fsBtn.classList.remove('hidden');
      syncVolumeUI();
      loadStreamAt(initialOffset);
    } else if (state.playerMode === 'audio') {
      audioWrap.classList.remove('hidden');
      transport.classList.remove('hidden');
      fsBtn.classList.add('hidden');
      syncVolumeUI();
      loadStreamAt(initialOffset);
    } else if (state.playerMode === 'embed' && item.type === 'youtube') {
      transport.classList.add('hidden');
      fsBtn.classList.add('hidden');
      embedWrap.classList.remove('hidden');
      const slot = $('player-embed-slot');
      if (isValidYouTubeId(item.id)) {
        const iframe = document.createElement('iframe');
        iframe.src = `https://www.youtube.com/embed/${encodeURIComponent(item.id)}?autoplay=1&rel=0`;
        iframe.setAttribute('allow', 'accelerometer; autoplay; clipboard-write; encrypted-media; gyroscope; picture-in-picture; web-share');
        iframe.setAttribute('allowfullscreen', '');
        iframe.setAttribute('referrerpolicy', 'strict-origin-when-cross-origin');
        iframe.title = item.title || 'YouTube Video Player';
        slot.appendChild(iframe);
      } else {
        const errP = document.createElement('p');
        errP.className = 'empty-state';
        errP.textContent = 'Mã video YouTube không hợp lệ để nhúng.';
        slot.appendChild(errP);
      }
    }

    card.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
    renderQueueUI();
  }

  function playTrack(track) {
    if (!track) return;
    state.currentMedia = {
      type: track.type || 'youtube',
      id: track.id || '',
      url: track.url || '',
      title: track.title || track.id || 'Không rõ tiêu đề',
      channel: track.channel || '',
      source: track.source || '',
      duration: track.duration || 0,
      live: Boolean(track.live),
    };
    if (track.type === 'library_audio' || track.type === 'radio') {
      state.playerMode = 'audio';
    } else if (track.type === 'library_video') {
      state.playerMode = 'video';
    } else {
      state.playerMode = track.mode === 'audio' ? 'audio' : 'video';
    }
    renderActivePlayer(0);
    if (track.type === 'youtube' && track.id) {
      loadRelatedVideos(track.id, state.lastSearchQuery || track.title || '');
    }
  }

  function setPlayQueue(tracks, startIndex = 0) {
    const arr = Array.isArray(tracks) ? tracks.filter(Boolean) : [];
    state.playQueue = arr;
    if (arr.length === 0) {
      state.queueIndex = -1;
      renderQueueUI();
      return;
    }
    state.queueIndex = Math.max(0, Math.min(arr.length - 1, startIndex));
    playTrack(arr[state.queueIndex]);
  }

  function addToPlayQueue(track) {
    if (!track) return;
    state.playQueue.push(track);
    if (state.queueIndex < 0) {
      state.queueIndex = state.playQueue.length - 1;
    }
    renderQueueUI();
    showToast(`Đã thêm "${track.title || track.id}" vào hàng đợi.`, 'success', 2000);
  }

  function playNextTrack(auto = false) {
    const q = state.playQueue;
    if (q.length === 0) return;
    if (auto && state.repeatMode === 'one') {
      loadStreamAt(0);
      return;
    }
    if (state.shuffle && q.length > 1) {
      let nextIdx = state.queueIndex;
      while (nextIdx === state.queueIndex) {
        nextIdx = Math.floor(Math.random() * q.length);
      }
      state.queueIndex = nextIdx;
      playTrack(q[nextIdx]);
      return;
    }
    if (state.queueIndex + 1 < q.length) {
      state.queueIndex += 1;
      playTrack(q[state.queueIndex]);
    } else if (state.repeatMode === 'all') {
      state.queueIndex = 0;
      playTrack(q[0]);
    }
  }

  function playPrevTrack() {
    const el = getActiveMediaEl();
    if (el && (state.seekOffsetSec + (el.currentTime || 0)) > 5) {
      loadStreamAt(0);
      return;
    }
    const q = state.playQueue;
    if (q.length === 0) return;
    if (state.queueIndex > 0) {
      state.queueIndex -= 1;
    } else if (state.repeatMode === 'all') {
      state.queueIndex = q.length - 1;
    } else {
      state.queueIndex = 0;
    }
    playTrack(q[state.queueIndex]);
  }

  function renderQueueUI() {
    const cnt = $('player-queue-count');
    const posBadge = $('player-queue-pos-badge');
    const drawer = $('player-queue-drawer');
    const list = $('player-queue-list');
    const shuffleBtn = $('player-shuffle-btn');
    const repeatBtn = $('player-repeat-btn');
    const repeatBadge = $('player-repeat-badge');

    if (cnt) cnt.textContent = String(state.playQueue.length);
    if (posBadge) {
      if (state.playQueue.length > 1 && state.queueIndex >= 0) {
        posBadge.textContent = `${state.queueIndex + 1} / ${state.playQueue.length}`;
        posBadge.classList.remove('hidden');
      } else {
        posBadge.classList.add('hidden');
      }
    }
    if (shuffleBtn) shuffleBtn.classList.toggle('active', state.shuffle);
    if (repeatBtn) {
      repeatBtn.classList.toggle('active', state.repeatMode !== 'off');
      repeatBtn.title = state.repeatMode === 'one'
        ? 'Lặp lại: 1 bài'
        : (state.repeatMode === 'all' ? 'Lặp lại: Danh sách' : 'Lặp lại: Tắt');
    }
    if (repeatBadge) repeatBadge.classList.toggle('hidden', state.repeatMode !== 'one');
    if (drawer) drawer.classList.toggle('hidden', !state.queueOpen);
    if (!list) return;

    if (state.playQueue.length === 0) {
      list.innerHTML = '<div class="muted small" style="padding:8px;">Hàng đợi trống.</div>';
      return;
    }
    list.innerHTML = state.playQueue.map((tr, i) => {
      const active = i === state.queueIndex ? ' active' : '';
      const typeLabel = tr.type === 'library_audio' ? 'MP3' : (tr.type === 'library_video' ? 'Video NAS' : (tr.mode === 'audio' ? 'YT Audio' : 'YT Video'));
      return `
        <div class="queue-item${active}" data-q-idx="${i}">
          <div class="queue-item-info">
            <div class="queue-item-title">${i + 1}. ${escapeHtml(tr.title || tr.id || '')}</div>
            <div class="queue-item-sub">${escapeHtml(typeLabel)}${tr.channel ? ' · ' + escapeHtml(tr.channel) : ''}</div>
          </div>
          <button type="button" class="btn btn--ghost btn--sm" data-q-remove="${i}" title="Bỏ khỏi hàng đợi">✕</button>
        </div>
      `;
    }).join('');
  }

  function playYouTubeItem(item, mode = 'video') {
    if (!item || !item.id) return;
    state.currentMedia = {
      type: 'youtube',
      id: item.id,
      title: item.title || 'Không rõ tiêu đề',
      channel: item.channel || '',
      duration: item.duration || '',
      live: Boolean(item.live),
    };
    state.playerMode = mode;
    renderActivePlayer();
    loadRelatedVideos(item.id, state.lastSearchQuery || item.title || '');
  }

  function playRadioStation(radio) {
    if (!radio || !radio.url) return;
    state.currentMedia = {
      type: 'radio',
      title: radio.name || 'Đài Radio',
      channel: radio.source || 'Radio trực tuyến',
      url: radio.url,
      source: radio.source || '',
      live: true,
    };
    state.playerMode = 'audio';
    renderActivePlayer();
  }

  function buildVideoCard(item, idx, listType) {
    const thumbUrl = safeUrl(item.thumb, true);
    const durText = formatDuration(item.duration);
    const liveHtml = item.live ? '<span class="thumb-badge thumb-badge--live">LIVE</span>' : (durText ? `<span class="thumb-badge">${escapeHtml(durText)}</span>` : '');
    const thumbHtml = thumbUrl
      ? `<img src="${escapeHtml(thumbUrl)}" alt="${escapeHtml(item.title || '')}" loading="lazy" data-fallback-img="1">`
      : '<div class="thumb-fallback" aria-hidden="true"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><rect x="2" y="5" width="20" height="14" rx="3"></rect><polygon points="10,9 16,12 10,15" fill="currentColor" stroke="none"></polygon></svg></div>';

    return `
      <article class="video-card" data-list="${escapeHtml(listType)}" data-index="${idx}">
        <div class="video-thumb-wrap">
          ${thumbHtml}
          ${liveHtml}
        </div>
        <div class="video-body">
          <h3 class="video-title" title="${escapeHtml(item.title || '')}">${escapeHtml(item.title || 'Không rõ tiêu đề')}</h3>
          <div class="video-channel">${escapeHtml(item.channel || 'YouTube')}</div>
          <div class="video-actions">
            <button type="button" class="btn btn--primary btn--sm" data-play-action="video">Xem</button>
            <button type="button" class="btn btn--secondary btn--sm" data-play-action="audio">Audio</button>
            <button type="button" class="btn btn--ghost btn--sm" data-card-action="download" title="Tải MP3 / 1K / 2K / 4K">Tải</button>
            <button type="button" class="btn btn--ghost btn--sm" data-card-action="playlist" title="Thêm vào Playlist / Hàng đợi">+ PL</button>
          </div>
        </div>
      </article>
    `;
  }

  function attachFallbackImageHandlers(container) {
    container.querySelectorAll('img[data-fallback-img]').forEach((img) => {
      img.addEventListener('error', () => {
        const fallback = document.createElement('div');
        fallback.className = 'thumb-fallback';
        fallback.setAttribute('aria-hidden', 'true');
        fallback.innerHTML = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><rect x="2" y="5" width="20" height="14" rx="3"></rect><polygon points="10,9 16,12 10,15" fill="currentColor" stroke="none"></polygon></svg>';
        img.replaceWith(fallback);
      }, { once: true });
    });
  }

  async function searchYouTube(query) {
    const q = query.trim();
    if (!q) {
      showToast('Vui lòng nhập từ khóa tìm kiếm YouTube.', 'warning');
      return;
    }
    state.lastSearchQuery = q;
    const grid = $('yt-results-grid');
    const countEl = $('yt-results-count');
    const btn = $('yt-search-btn');

    setButtonLoading(btn, true, 'Đang tìm...');
    grid.innerHTML = '<div class="empty-state"><div class="spinner" style="margin:0 auto 10px;"></div><p>Đang tìm kiếm trên YouTube...</p></div>';
    countEl.textContent = '';

    try {
      const res = await fetch(`/search?q=${encodeURIComponent(q)}&n=20`, {
        credentials: 'same-origin',
      });
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      const items = await res.json();
      state.ytResults = Array.isArray(items) ? items : [];

      if (state.ytResults.length === 0) {
        grid.innerHTML = '<div class="empty-state"><p>Không tìm thấy kết quả phù hợp. Hãy thử từ khóa khác.</p></div>';
        countEl.textContent = '0 kết quả';
        return;
      }

      grid.innerHTML = state.ytResults.map((item, i) => buildVideoCard(item, i, 'search')).join('');
      attachFallbackImageHandlers(grid);
      countEl.textContent = `${state.ytResults.length} kết quả`;
    } catch (err) {
      grid.innerHTML = `<div class="empty-state"><p class="text-danger">Lỗi tìm kiếm: ${escapeHtml(err.message)}</p></div>`;
      showToast(`Tìm kiếm YouTube lỗi: ${err.message}`, 'error');
    } finally {
      setButtonLoading(btn, false);
    }
  }

  async function loadRelatedVideos(videoId, q = '') {
    const card = $('yt-related-card');
    const grid = $('yt-related-grid');
    const countEl = $('yt-related-count');
    if (!videoId) {
      card.classList.add('hidden');
      return;
    }

    card.classList.remove('hidden');
    grid.innerHTML = '<div class="empty-state"><div class="spinner" style="margin:0 auto 8px;"></div><p>Đang tải bài gợi ý tiếp theo...</p></div>';
    countEl.textContent = '';

    try {
      const params = new URLSearchParams({ id: videoId, n: '20' });
      if (q) params.set('q', q);
      const res = await fetch(`/related?${params.toString()}`, {
        credentials: 'same-origin',
      });
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      const items = await res.json();
      state.ytRelated = Array.isArray(items) ? items : [];

      if (state.ytRelated.length === 0) {
        card.classList.add('hidden');
        return;
      }

      grid.innerHTML = state.ytRelated.map((item, i) => buildVideoCard(item, i, 'related')).join('');
      attachFallbackImageHandlers(grid);
      countEl.textContent = `${state.ytRelated.length} gợi ý`;
    } catch {
      card.classList.add('hidden');
    }
  }

  async function loadRadios(query = '') {
    const list = $('radio-list');
    list.innerHTML = '<div class="empty-state"><div class="spinner" style="margin:0 auto 8px;"></div><p>Đang tải danh sách đài Radio...</p></div>';

    try {
      const url = query.trim() ? `/radio?q=${encodeURIComponent(query.trim())}` : '/radio';
      const res = await fetch(url, { credentials: 'same-origin' });
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      const items = await res.json();
      state.radioItems = Array.isArray(items) ? items : [];
      state.radioLoaded = true;

      if (state.radioItems.length === 0) {
        list.innerHTML = '<div class="empty-state"><p>Không có đài Radio nào phù hợp.</p></div>';
        return;
      }

      list.innerHTML = state.radioItems.map((r, i) => {
        const logoUrl = safeUrl(r.logo, true);
        const logoHtml = logoUrl
          ? `<img src="${escapeHtml(logoUrl)}" alt="" loading="lazy" data-fallback-logo="1">`
          : '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><circle cx="12" cy="12" r="2"></circle><path d="M16.24 7.76a6 6 0 0 1 0 8.49m-8.48-.01a6 6 0 0 1 0-8.49m11.31-2.82a10 10 0 0 1 0 14.14m-14.14 0a10 10 0 0 1 0-14.14"></path></svg>';
        return `
          <div class="radio-card" data-radio-index="${i}">
            <div class="radio-logo">${logoHtml}</div>
            <div class="radio-info">
              <div class="radio-name" title="${escapeHtml(r.name || '')}">${escapeHtml(r.name || 'Radio')}</div>
              <div class="radio-source">${escapeHtml(r.source || 'Stream')}</div>
            </div>
            <button type="button" class="btn btn--secondary btn--sm" data-play-radio="${i}">Nghe</button>
          </div>
        `;
      }).join('');

      list.querySelectorAll('img[data-fallback-logo]').forEach((img) => {
        img.addEventListener('error', () => {
          img.replaceWith(document.createTextNode('📻'));
        }, { once: true });
      });
    } catch (err) {
      list.innerHTML = `<div class="empty-state"><p class="text-danger">Không thể tải Radio: ${escapeHtml(err.message)}</p></div>`;
    }
  }

  function bindYouTube() {
    $('yt-search-form').addEventListener('submit', (e) => {
      e.preventDefault();
      searchYouTube($('yt-search-input').value);
    });

    $('player-close-btn').addEventListener('click', () => {
      stopMediaPlayer();
      showToast('Đã dừng phát và giải phóng luồng.', 'info', 2000);
    });

    document.querySelectorAll('[data-player-mode]').forEach((btn) => {
      btn.addEventListener('click', () => {
        if (!state.currentMedia || btn.disabled) return;
        const mode = btn.dataset.playerMode;
        if (state.playerMode === mode) return;
        const el = getActiveMediaEl();
        const curPos = (state.currentMedia.live || state.currentMedia.type === 'radio')
          ? 0
          : Math.floor(state.seekOffsetSec + (el && Number.isFinite(el.currentTime) ? el.currentTime : 0));
        state.playerMode = mode;
        renderActivePlayer(curPos);
      });
    });

    $('player-quality').addEventListener('change', (e) => {
      state.playerQuality = e.target.value;
      if (state.currentMedia && state.currentMedia.type === 'youtube' && state.playerMode === 'video') {
        const el = getActiveMediaEl();
        const curPos = state.currentMedia.live
          ? 0
          : Math.floor(state.seekOffsetSec + (el && Number.isFinite(el.currentTime) ? el.currentTime : 0));
        renderActivePlayer(curPos);
      }
    });

    // Transport & Timeline controls
    const togglePlayPause = () => {
      const el = getActiveMediaEl();
      if (!el || !state.currentMedia) return;
      if (el.paused || el.ended) {
        if (el.error || el.readyState === 0 || !el.getAttribute('src')) {
          loadStreamAt(state.seekOffsetSec);
          return;
        }
        el.play().catch(() => {
          loadStreamAt(state.seekOffsetSec);
        });
      } else {
        el.pause();
      }
    };

    $('player-play-btn')?.addEventListener('click', togglePlayPause);
    $('player-video')?.addEventListener('click', togglePlayPause);
    $('player-video')?.addEventListener('dblclick', () => {
      const stage = $('player-stage');
      if (!stage) return;
      if (document.fullscreenElement) {
        document.exitFullscreen?.().catch(() => {});
      } else {
        stage.requestFullscreen?.().catch(() => {});
      }
    });

    $('player-fullscreen-btn')?.addEventListener('click', () => {
      const stage = $('player-stage');
      if (!stage) return;
      if (document.fullscreenElement) {
        document.exitFullscreen?.().catch(() => {});
      } else {
        stage.requestFullscreen?.().catch(() => {});
      }
    });

    const seekEl = $('player-seek');
    if (seekEl) {
      seekEl.addEventListener('input', () => {
        if (seekEl.disabled) return;
        state.seekDragging = true;
        const val = Math.max(0, Number(seekEl.value) || 0);
        const max = Math.max(1, Number(seekEl.max) || 1);
        $('player-time-current').textContent = formatTimeClock(val);
        seekEl.style.setProperty('--seek-pct', `${Math.min(100, Math.max(0, (val / max) * 100))}%`);
      });

      seekEl.addEventListener('change', () => {
        if (seekEl.disabled) return;
        state.seekDragging = false;
        const target = Math.max(0, Math.floor(Number(seekEl.value) || 0));
        const el = getActiveMediaEl();
        if (el && target >= state.seekOffsetSec && el.buffered && el.buffered.length > 0) {
          const rel = target - state.seekOffsetSec;
          for (let i = 0; i < el.buffered.length; i += 1) {
            if (rel >= el.buffered.start(i) && rel <= el.buffered.end(i)) {
              try {
                el.currentTime = rel;
                syncTimelineUI();
                return;
              } catch {}
            }
          }
        }
        loadStreamAt(target);
      });
    }

    $('player-mute-btn')?.addEventListener('click', () => {
      state.muted = !state.muted;
      if (!state.muted && state.volume <= 0.01) state.volume = 0.5;
      const el = getActiveMediaEl();
      if (el) {
        el.muted = state.muted;
        el.volume = state.volume;
      }
      syncVolumeUI();
    });

    $('player-volume')?.addEventListener('input', (e) => {
      const v = Math.min(1, Math.max(0, Number(e.target.value) || 0));
      state.volume = v;
      state.muted = v <= 0.001;
      const el = getActiveMediaEl();
      if (el) {
        el.volume = v;
        el.muted = state.muted;
      }
      syncVolumeUI();
    });

    $('player-prev-btn')?.addEventListener('click', playPrevTrack);
    $('player-next-btn')?.addEventListener('click', () => playNextTrack(false));
    $('player-shuffle-btn')?.addEventListener('click', () => {
      state.shuffle = !state.shuffle;
      renderQueueUI();
    });
    $('player-repeat-btn')?.addEventListener('click', () => {
      const order = ['off', 'all', 'one'];
      state.repeatMode = order[(order.indexOf(state.repeatMode) + 1) % order.length];
      renderQueueUI();
    });
    $('player-queue-toggle')?.addEventListener('click', () => {
      state.queueOpen = !state.queueOpen;
      renderQueueUI();
    });
    $('player-queue-clear')?.addEventListener('click', () => {
      state.playQueue = [];
      state.queueIndex = -1;
      renderQueueUI();
    });
    $('player-queue-list')?.addEventListener('click', (e) => {
      const rmBtn = e.target.closest('[data-q-remove]');
      if (rmBtn) {
        const idx = Number(rmBtn.dataset.qRemove);
        if (Number.isFinite(idx) && idx >= 0 && idx < state.playQueue.length) {
          state.playQueue.splice(idx, 1);
          if (idx < state.queueIndex) state.queueIndex -= 1;
          else if (idx === state.queueIndex && state.queueIndex >= state.playQueue.length) {
            state.queueIndex = state.playQueue.length - 1;
          }
          renderQueueUI();
        }
        return;
      }
      const row = e.target.closest('[data-q-idx]');
      if (!row) return;
      const idx = Number(row.dataset.qIdx);
      if (Number.isFinite(idx) && state.playQueue[idx]) {
        state.queueIndex = idx;
        playTrack(state.playQueue[idx]);
      }
    });

    [$('player-video'), $('player-audio')].forEach((mediaEl) => {
      if (!mediaEl) return;
      let waitTimer = null;
      let lastTime = 0;
      const clearWaitOverlay = () => {
        if (waitTimer) {
          window.clearTimeout(waitTimer);
          waitTimer = null;
        }
        setPlayerLoading(false);
      };

      mediaEl.addEventListener('loadstart', () => { lastTime = 0; });
      mediaEl.addEventListener('emptied', () => { lastTime = 0; clearWaitOverlay(); });
      mediaEl.addEventListener('timeupdate', () => {
        syncTimelineUI();
        if (mediaEl === getActiveMediaEl() && !mediaEl.paused && (mediaEl.currentTime > lastTime + 0.04 || mediaEl.readyState >= 3)) {
          clearWaitOverlay();
        }
        lastTime = mediaEl.currentTime || 0;
      });
      mediaEl.addEventListener('play', syncTimelineUI);
      mediaEl.addEventListener('pause', () => {
        syncTimelineUI();
        if (mediaEl === getActiveMediaEl()) clearWaitOverlay();
      });
      mediaEl.addEventListener('ended', () => {
        syncTimelineUI();
        if (mediaEl === getActiveMediaEl()) {
          clearWaitOverlay();
          playNextTrack(true);
        }
      });
      mediaEl.addEventListener('waiting', () => {
        if (mediaEl !== getActiveMediaEl()) return;
        if (waitTimer) window.clearTimeout(waitTimer);
        waitTimer = window.setTimeout(() => {
          waitTimer = null;
          if (mediaEl === getActiveMediaEl() && !mediaEl.paused && mediaEl.readyState < 3) {
            setPlayerLoading(true, 'Đang đệm dữ liệu...');
          }
        }, 350);
      });
      mediaEl.addEventListener('playing', () => {
        if (mediaEl === getActiveMediaEl()) {
          clearWaitOverlay();
          syncTimelineUI();
        }
      });
      mediaEl.addEventListener('canplay', () => {
        if (mediaEl === getActiveMediaEl()) clearWaitOverlay();
      });
      mediaEl.addEventListener('canplaythrough', () => {
        if (mediaEl === getActiveMediaEl()) clearWaitOverlay();
      });
      mediaEl.addEventListener('seeked', () => {
        if (mediaEl === getActiveMediaEl()) clearWaitOverlay();
      });
      mediaEl.addEventListener('error', () => {
        if (mediaEl === getActiveMediaEl()) clearWaitOverlay();
      });
      mediaEl.addEventListener('loadedmetadata', () => {
        if (mediaEl === getActiveMediaEl()) {
          if (state.activeDurationSec <= 0 && Number.isFinite(mediaEl.duration) && mediaEl.duration > 0) {
            state.activeDurationSec = Math.floor(mediaEl.duration);
          }
          syncTimelineUI();
        }
      });
    });

    const handleGridClick = (e) => {
      const card = e.target.closest('.video-card');
      if (!card) return;
      const listType = card.dataset.list;
      const idx = Number(card.dataset.index);
      const sourceList = listType === 'related' ? state.ytRelated : state.ytResults;
      const item = sourceList[idx];
      if (!item) return;

      const cardBtn = e.target.closest('[data-card-action]');
      if (cardBtn) {
        if (cardBtn.dataset.cardAction === 'download') {
          openDownloadModal(item);
        } else if (cardBtn.dataset.cardAction === 'playlist') {
          openAddToPlaylistModal({
            type: 'youtube',
            mode: 'audio',
            id: item.id,
            title: item.title || item.id,
            channel: item.channel || '',
            duration: Number(item.duration) || 0,
            thumb: item.thumb || '',
          });
        }
        return;
      }

      const btn = e.target.closest('[data-play-action]');
      if (!btn) return;
      const mode = btn.dataset.playAction === 'audio' ? 'audio' : 'video';
      const queue = sourceList.map((it) => ({
        type: 'youtube',
        mode,
        id: it.id,
        title: it.title || it.id,
        channel: it.channel || '',
        duration: Number(it.duration) || 0,
        thumb: it.thumb || '',
        live: Boolean(it.live),
      }));
      setPlayQueue(queue, idx);
    };

    $('yt-results-grid').addEventListener('click', handleGridClick);
    $('yt-related-grid').addEventListener('click', handleGridClick);

    $('radio-filter-form').addEventListener('submit', (e) => {
      e.preventDefault();
      loadRadios($('radio-filter-input').value);
    });

    $('radio-list').addEventListener('click', (e) => {
      const btn = e.target.closest('[data-play-radio]');
      if (!btn) return;
      const radio = state.radioItems[Number(btn.dataset.playRadio)];
      if (radio) playRadioStation(radio);
    });
  }

  /* -------------------------------------------------------------------------- */
  /* Tab 3: Music Library                                                       */
  /* -------------------------------------------------------------------------- */

  function stopLibraryPreview() {
    // Unified into global persistent player.
  }

  function playLibraryPreview(item) {
    if (!item || !item.id) return;
    playTrack({
      type: 'library_audio',
      mode: 'audio',
      id: item.id,
      title: item.title || item.id,
      channel: item.artist || 'Nhạc offline',
    });
  }

  async function loadMusicLibrary(query = '') {
    state.musicQuery = query.trim();
    const tbody = $('lib-table-body');
    tbody.innerHTML = '<tr><td colspan="5" class="table-empty">Đang tải danh sách nhạc...</td></tr>';

    try {
      const path = state.musicQuery
        ? `/api/admin/music?q=${encodeURIComponent(state.musicQuery)}`
        : '/api/admin/music';
      const data = await apiJson(path);
      state.musicLoaded = true;

      const items = Array.isArray(data && data.items) ? data.items : [];
      state.musicItems = items;

      $('lib-total-count').textContent = String((data && data.total_count) ?? items.length);
      $('lib-total-bytes').textContent = formatBytes((data && data.total_bytes) ?? 0);

      if (items.length === 0) {
        tbody.innerHTML = '<tr><td colspan="5" class="table-empty">Chưa có bài hát nào trong kho nhạc.</td></tr>';
        return;
      }

      tbody.innerHTML = items.map((item, idx) => `
        <tr data-music-index="${idx}">
          <td><strong>${escapeHtml(item.title || item.id || '')}</strong></td>
          <td class="muted">${escapeHtml(item.artist || '--')}</td>
          <td class="col-num mono">${escapeHtml(formatBytes(item.size))}</td>
          <td class="muted small">${escapeHtml(formatDateTime(item.mtime))}</td>
          <td class="col-actions">
            <div class="table-actions">
              <button type="button" class="btn btn--secondary btn--sm" data-lib-action="play">Nghe</button>
              <a class="btn btn--ghost btn--sm" href="/api/admin/media/download?scope=music&f=${encodeURIComponent(item.id)}" title="Tải về máy local">Tải</a>
              <button type="button" class="btn btn--ghost btn--sm" data-lib-action="playlist" title="Thêm vào Playlist">+ PL</button>
              <button type="button" class="btn btn--ghost btn--sm" data-lib-action="rename">Đổi tên</button>
              <button type="button" class="btn btn--danger-soft btn--sm" data-lib-action="delete">Xóa</button>
            </div>
          </td>
        </tr>
      `).join('');
    } catch (err) {
      if (err.status !== 401) {
        tbody.innerHTML = `<tr><td colspan="5" class="table-empty text-danger">Lỗi tải kho nhạc: ${escapeHtml(err.message)}</td></tr>`;
        showToast(`Không thể tải kho nhạc: ${err.message}`, 'error');
      }
    }
  }

  function uploadMusicFiles(fileList) {
    const files = Array.from(fileList || []).filter((f) => f && f.size >= 0);
    if (files.length === 0) return;

    const progressWrap = $('upload-progress-wrap');
    const progressLabel = $('upload-progress-label');
    const progressPct = $('upload-progress-pct');
    const progressBar = $('upload-progress-bar');
    const resultBox = $('upload-result-box');

    const formData = new FormData();
    files.forEach((f) => formData.append('files', f));

    progressWrap.classList.remove('hidden');
    resultBox.classList.add('hidden');
    progressLabel.textContent = `Đang tải lên ${files.length} tệp...`;
    progressPct.textContent = '0%';
    progressBar.style.width = '0%';

    const xhr = new XMLHttpRequest();
    xhr.open('POST', '/api/admin/music/upload', true);
    xhr.withCredentials = true;

    xhr.upload.onprogress = (e) => {
      if (e.lengthComputable) {
        const pct = Math.min(100, Math.round((e.loaded / e.total) * 100));
        progressPct.textContent = `${pct}%`;
        progressBar.style.width = `${pct}%`;
        progressLabel.textContent = `Đang tải lên (${formatBytes(e.loaded)} / ${formatBytes(e.total)})...`;
      }
    };

    xhr.onload = () => {
      progressWrap.classList.add('hidden');
      $('upload-file-input').value = '';

      if (xhr.status === 401) {
        handleUnauthorized();
        return;
      }

      let data = null;
      try {
        data = JSON.parse(xhr.responseText || '{}');
      } catch {
        data = null;
      }

      if (xhr.status < 200 || xhr.status >= 300) {
        const errMsg = (data && (data.error || data.message)) || `Lỗi HTTP ${xhr.status}`;
        showToast(`Tải lên thất bại: ${errMsg}`, 'error');
        resultBox.className = 'upload-result alert alert--danger';
        resultBox.textContent = `Tải lên thất bại: ${errMsg}`;
        resultBox.classList.remove('hidden');
        return;
      }

      const uploaded = Array.isArray(data && data.uploaded) ? data.uploaded : [];
      const errors = Array.isArray(data && data.errors) ? data.errors : [];

      const parts = [];
      if (uploaded.length > 0) {
        parts.push(`<div class="text-success"><strong>Đã tải lên thành công ${uploaded.length} tệp.</strong></div>`);
      }
      if (errors.length > 0) {
        const errItems = errors.map((item) => {
          const text = typeof item === 'string'
            ? item
            : (item && (item.error || item.message || item.name || item.file)) || JSON.stringify(item);
          return `<li>${escapeHtml(text)}</li>`;
        }).join('');
        parts.push(`<div class="text-danger" style="margin-top:6px;"><strong>${errors.length} tệp bị lỗi:</strong><ul>${errItems}</ul></div>`);
      }

      resultBox.className = 'upload-result';
      resultBox.innerHTML = parts.join('') || 'Hoàn tất tải lên.';
      resultBox.classList.remove('hidden');

      if (uploaded.length > 0 && errors.length === 0) {
        showToast(`Đã tải lên ${uploaded.length} bài hát!`, 'success');
      } else if (uploaded.length > 0 && errors.length > 0) {
        showToast(`Tải lên ${uploaded.length} tệp thành công, ${errors.length} lỗi.`, 'warning');
      } else if (errors.length > 0) {
        showToast(`Không thể tải lên (${errors.length} lỗi).`, 'error');
      }

      loadMusicLibrary(state.musicQuery);
      loadDashboard({ silent: true });
    };

    xhr.onerror = () => {
      progressWrap.classList.add('hidden');
      $('upload-file-input').value = '';
      showToast('Lỗi mạng khi tải tệp lên máy chủ.', 'error');
    };

    xhr.send(formData);
  }

  function bindLibrary() {
    const dropzone = $('upload-dropzone');
    const fileInput = $('upload-file-input');

    dropzone.addEventListener('click', () => fileInput.click());
    dropzone.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' || e.key === ' ') {
        e.preventDefault();
        fileInput.click();
      }
    });

    fileInput.addEventListener('change', () => {
      if (fileInput.files && fileInput.files.length > 0) {
        uploadMusicFiles(fileInput.files);
      }
    });

    ['dragenter', 'dragover'].forEach((evt) => {
      dropzone.addEventListener(evt, (e) => {
        e.preventDefault();
        dropzone.classList.add('dragover');
      });
    });
    ['dragleave', 'drop'].forEach((evt) => {
      dropzone.addEventListener(evt, (e) => {
        e.preventDefault();
        dropzone.classList.remove('dragover');
      });
    });
    dropzone.addEventListener('drop', (e) => {
      const files = e.dataTransfer && e.dataTransfer.files;
      if (files && files.length > 0) {
        uploadMusicFiles(files);
      }
    });

    $('lib-preview-close')?.addEventListener('click', stopLibraryPreview);

    $('lib-play-all-btn')?.addEventListener('click', () => {
      if (state.musicItems.length === 0) {
        showToast('Chưa có bài hát nào để phát.', 'warning');
        return;
      }
      const q = state.musicItems.map((it) => ({
        type: 'library_audio',
        mode: 'audio',
        id: it.id,
        title: it.title || it.id,
        channel: it.artist || 'Nhạc offline',
      }));
      setPlayQueue(q, 0);
    });

    $('lib-search-form').addEventListener('submit', (e) => {
      e.preventDefault();
      loadMusicLibrary($('lib-search-input').value);
    });
    $('lib-refresh-btn').addEventListener('click', () => {
      loadMusicLibrary($('lib-search-input').value);
    });

    $('lib-table-body').addEventListener('click', async (e) => {
      const btn = e.target.closest('[data-lib-action]');
      if (!btn) return;
      const row = btn.closest('tr[data-music-index]');
      if (!row) return;
      const item = state.musicItems[Number(row.dataset.musicIndex)];
      if (!item) return;

      const action = btn.dataset.libAction;
      if (action === 'play') {
        const q = state.musicItems.map((it) => ({
          type: 'library_audio',
          mode: 'audio',
          id: it.id,
          title: it.title || it.id,
          channel: it.artist || 'Nhạc offline',
        }));
        setPlayQueue(q, Number(row.dataset.musicIndex) || 0);
      } else if (action === 'playlist') {
        openAddToPlaylistModal({
          type: 'library_audio',
          mode: 'audio',
          id: item.id,
          title: item.title || item.id,
          channel: item.artist || 'Nhạc offline',
        });
      } else if (action === 'rename') {
        openRenameModal(item.id, item.title || item.id, 'music');
      } else if (action === 'delete') {
        const ok = await confirmDialog({
          title: 'Xóa bài hát',
          message: `Bạn có chắc chắn muốn xóa bài hát "${item.title || item.id}"? Hành động này không thể hoàn tác.`,
          okText: 'Xóa bài hát',
          okClass: 'btn--danger',
        });
        if (!ok) return;
        try {
          await apiJson(`/api/admin/music?id=${encodeURIComponent(item.id)}`, { method: 'DELETE' });
          showToast('Đã xóa bài hát.', 'success');
          loadMusicLibrary(state.musicQuery);
          loadDashboard({ silent: true });
        } catch (err) {
          showToast(`Xóa thất bại: ${err.message}`, 'error');
        }
      }
    });
  }

  /* -------------------------------------------------------------------------- */
  /* Tab 4: YouTube Cookies                                                     */
  /* -------------------------------------------------------------------------- */

  function renderCookiesStatus(info) {
    const banner = $('cookies-status-banner');
    const title = $('cookies-status-title');
    const meta = $('cookies-status-meta');
    const delBtn = $('btn-delete-cookies');

    if (info && info.exists) {
      banner.className = 'status-banner status-banner--ok';
      title.textContent = 'Đã nạp cookies.txt';
      meta.textContent = `Dung lượng: ${formatBytes(info.size)} · Cập nhật: ${formatDateTime(info.updated_at)}`;
      delBtn.disabled = false;
    } else {
      banner.className = 'status-banner status-banner--warn';
      title.textContent = 'Chưa nạp cookies.txt';
      meta.textContent = 'YouTube có thể chặn bot nếu máy chủ chạy trên IP VPS/Cloud.';
      delBtn.disabled = true;
    }
  }

  async function loadCookiesStatus() {
    try {
      const info = await apiJson('/api/admin/cookies');
      state.cookiesLoaded = true;
      renderCookiesStatus(info);
    } catch (err) {
      if (err.status !== 401) {
        showToast(`Không thể kiểm tra cookies: ${err.message}`, 'error');
      }
    }
  }

  function bindCookies() {
    $('cookies-form').addEventListener('submit', async (e) => {
      e.preventDefault();
      const fileInput = $('cookies-file');
      const textarea = $('cookies-textarea');
      const file = fileInput.files && fileInput.files[0];
      const content = textarea.value.trim();
      const btn = $('btn-save-cookies');

      if (!file && !content) {
        showToast('Vui lòng chọn tệp cookies.txt hoặc dán nội dung Netscape.', 'warning');
        return;
      }

      setButtonLoading(btn, true, 'Đang lưu...');
      try {
        let data;
        if (file) {
          const fd = new FormData();
          fd.append('file', file);
          data = await apiJson('/api/admin/cookies', { method: 'POST', body: fd });
        } else {
          data = await apiJson('/api/admin/cookies', { method: 'POST', body: { content } });
        }

        // Clear sensitive inputs immediately after saving
        fileInput.value = '';
        textarea.value = '';

        renderCookiesStatus({ exists: true, size: data.size, updated_at: data.updated_at });
        setAlert($('cookies-test-result'), '');
        showToast('Đã lưu cookies.txt thành công!', 'success');
        loadDashboard({ silent: true });
      } catch (err) {
        showToast(`Lưu cookies thất bại: ${err.message}`, 'error');
      } finally {
        setButtonLoading(btn, false);
      }
    });

    $('btn-test-cookies').addEventListener('click', async () => {
      const btn = $('btn-test-cookies');
      const resultEl = $('cookies-test-result');
      setButtonLoading(btn, true, 'Đang kiểm tra...');
      setAlert(resultEl, '');

      try {
        const res = await apiJson('/api/admin/cookies/test', { method: 'POST' });
        if (res && res.ok) {
          const used = res.cookies_used ? ' (có sử dụng cookies)' : ' (không sử dụng cookies)';
          setAlert(resultEl, `Kiểm tra thành công! Đã đọc được video: "${res.title || 'YouTube OK'}"${used}.`, 'success');
          showToast('Test YouTube thành công!', 'success');
        } else {
          setAlert(resultEl, `Kiểm tra thất bại: ${(res && res.error) || 'Không rõ lỗi'}.`, 'danger');
          showToast('Test YouTube thất bại.', 'error');
        }
      } catch (err) {
        setAlert(resultEl, `Lỗi kiểm tra YouTube: ${err.message}`, 'danger');
        showToast(`Lỗi test YouTube: ${err.message}`, 'error');
      } finally {
        setButtonLoading(btn, false);
      }
    });

    $('btn-delete-cookies').addEventListener('click', async () => {
      const ok = await confirmDialog({
        title: 'Xóa cookies.txt',
        message: 'Bạn có chắc muốn xóa tệp cookies.txt đang lưu trên máy chủ?',
        okText: 'Xóa Cookies',
        okClass: 'btn--danger',
      });
      if (!ok) return;

      try {
        await apiJson('/api/admin/cookies', { method: 'DELETE' });
        renderCookiesStatus({ exists: false });
        setAlert($('cookies-test-result'), '');
        showToast('Đã xóa cookies.txt.', 'success');
        loadDashboard({ silent: true });
      } catch (err) {
        showToast(`Xóa cookies thất bại: ${err.message}`, 'error');
      }
    });
  }

  /* -------------------------------------------------------------------------- */
  /* Tab 5: Updates                                                             */
  /* -------------------------------------------------------------------------- */

  function populateHourSelect() {
    const sel = $('upd-auto-hour');
    if (!sel || sel.options.length > 0) return;
    for (let h = 0; h < 24; h++) {
      const opt = document.createElement('option');
      opt.value = String(h);
      opt.textContent = `${String(h).padStart(2, '0')}:00`;
      sel.appendChild(opt);
    }
  }

  function renderUpdatesStatus(u) {
    if (!u) return;
    if (u.app_version) state.currentAppVersion = u.app_version;

    $('updates-last-check').textContent = u.last_check
      ? `Lần kiểm tra cuối: ${formatDateTime(u.last_check)}`
      : 'Lần kiểm tra cuối: Chưa kiểm tra';

    $('updates-busy-banner').classList.toggle('hidden', !u.updating);

    // yt-dlp card
    $('upd-ytdlp-current').textContent = u.ytdlp_version || '--';
    $('upd-ytdlp-latest').textContent = u.ytdlp_latest || '--';
    const ytBadge = $('ytdlp-update-badge');
    if (u.ytdlp_update_available) {
      ytBadge.className = 'badge badge--warning';
      ytBadge.textContent = 'Có bản mới';
    } else if (u.ytdlp_latest) {
      ytBadge.className = 'badge badge--success';
      ytBadge.textContent = 'Đã mới nhất';
    } else {
      ytBadge.className = 'badge badge--neutral';
      ytBadge.textContent = 'Chưa kiểm tra';
    }

    $('upd-auto-ytdlp').checked = Boolean(u.auto_update_ytdlp);
    const hour = Number(u.auto_update_hour);
    $('upd-auto-hour').value = Number.isFinite(hour) && hour >= 0 && hour <= 23 ? String(hour) : '3';

    // App card
    $('upd-github-repo').textContent = u.github_repo || '--';
    $('upd-app-current').textContent = u.app_version || '--';
    $('upd-app-latest').textContent = u.app_latest || '--';

    const appBadge = $('app-update-badge');
    if (u.app_update_available) {
      appBadge.className = 'badge badge--warning';
      appBadge.textContent = 'Có bản mới';
    } else if (u.app_latest) {
      appBadge.className = 'badge badge--success';
      appBadge.textContent = 'Đã mới nhất';
    } else {
      appBadge.className = 'badge badge--neutral';
      appBadge.textContent = 'Chưa kiểm tra';
    }

    $('btn-update-app').disabled = !u.app_update_available || Boolean(u.updating);
    $('btn-rollback-app').disabled = !u.has_previous || Boolean(u.updating);

    // bgutil-pot card
    const potCurrent = $('upd-pot-current');
    const potLatest = $('upd-pot-latest');
    const potBadge = $('pot-update-badge');
    const potLink = $('upd-pot-release-link');
    const potBtn = $('btn-update-pot');
    if (potCurrent) potCurrent.textContent = u.pot_version || (u.pot_available ? 'Đã cài' : 'Chưa cài');
    if (potLatest) potLatest.textContent = u.pot_latest || '--';
    if (potBadge) {
      if (!u.pot_available) {
        potBadge.className = 'badge badge--neutral';
        potBadge.textContent = 'Chưa cài';
      } else if (u.pot_update_available) {
        potBadge.className = 'badge badge--warning';
        potBadge.textContent = 'Có bản mới';
      } else if (u.pot_latest) {
        potBadge.className = 'badge badge--success';
        potBadge.textContent = 'Đã mới nhất';
      } else {
        potBadge.className = 'badge badge--neutral';
        potBadge.textContent = 'Chưa kiểm tra';
      }
    }
    if (potLink) {
      const potRelUrl = safeUrl(u.pot_release_url, false);
      if (potRelUrl) {
        potLink.href = potRelUrl;
        potLink.classList.remove('hidden');
      } else {
        potLink.classList.add('hidden');
      }
    }
    if (potBtn) {
      potBtn.disabled = !u.pot_available || Boolean(u.updating);
    }

    // Update dot in sidebar
    const hasAnyUpdate = Boolean(u.ytdlp_update_available || u.app_update_available || u.pot_update_available);
    $('nav-update-dot').classList.toggle('hidden', !hasAnyUpdate);

    // Release notes (strictly textContent)
    const notesWrap = $('upd-release-notes-wrap');
    const notesPre = $('upd-release-notes');
    const releaseLink = $('upd-release-link');
    const notes = typeof u.app_release_notes === 'string' ? u.app_release_notes.trim() : '';
    const relUrl = safeUrl(u.app_release_url, false);

    if (notes || relUrl) {
      notesWrap.classList.remove('hidden');
      notesPre.textContent = notes || 'Không có ghi chú phát hành.';
      if (relUrl) {
        releaseLink.href = relUrl;
        releaseLink.classList.remove('hidden');
      } else {
        releaseLink.classList.add('hidden');
      }
    } else {
      notesWrap.classList.add('hidden');
    }
  }

  async function loadUpdatesStatus() {
    populateHourSelect();
    try {
      const data = await apiJson('/api/admin/updates/status');
      state.updatesLoaded = true;
      renderUpdatesStatus(data);
    } catch (err) {
      if (err.status !== 401) {
        showToast(`Không thể tải trạng thái cập nhật: ${err.message}`, 'error');
      }
    }
  }

  async function checkUpdates(triggerBtn) {
    setButtonLoading(triggerBtn, true, 'Đang kiểm tra...');
    try {
      const data = await apiJson('/api/admin/updates/check', { method: 'POST' });
      renderUpdatesStatus(data);
      if (data && (data.ytdlp_update_available || data.app_update_available || data.pot_update_available)) {
        showToast('Phát hiện phiên bản cập nhật mới!', 'warning');
      } else {
        showToast('Mọi thành phần đều đang ở phiên bản mới nhất.', 'success');
      }
    } catch (err) {
      showToast(`Kiểm tra cập nhật thất bại: ${err.message}`, 'error');
    } finally {
      setButtonLoading(triggerBtn, false);
    }
  }

  function pollHealthAndReload(titleText, msgText, expectedVersion = '') {
    const overlay = $('restart-overlay');
    const titleEl = $('restart-overlay-title');
    const msgEl = $('restart-overlay-msg');
    const statusEl = $('restart-overlay-status');

    titleEl.textContent = titleText;
    msgEl.textContent = msgText;
    statusEl.textContent = 'Đang chờ máy chủ khởi động lại...';
    overlay.classList.remove('hidden');

    let attempts = 0;
    let sawRestartOrDown = false;

    const tick = async () => {
      attempts++;
      statusEl.textContent = `Kiểm tra /health (lần ${attempts}/${HEALTH_POLL_MAX_ATTEMPTS})...`;
      try {
        const res = await fetch('/health', { cache: 'no-store', credentials: 'same-origin' });
        if (res.ok) {
          let health = null;
          try { health = await res.json(); } catch {}
          const normVer = (v) => String(v || '').trim().replace(/^v/i, '');
          const newVer = normVer(health && health.version);
          const versionChanged = expectedVersion && newVer && newVer === normVer(expectedVersion);
          const differentFromOld = newVer && state.currentAppVersion && newVer !== normVer(state.currentAppVersion);

          if (sawRestartOrDown || versionChanged || differentFromOld || attempts >= 4) {
            statusEl.textContent = 'Máy chủ đã sẵn sàng! Đang tải lại trang...';
            window.setTimeout(() => window.location.reload(), 600);
            return;
          }
        } else {
          sawRestartOrDown = true;
        }
      } catch {
        sawRestartOrDown = true;
      }

      if (attempts >= HEALTH_POLL_MAX_ATTEMPTS) {
        statusEl.textContent = 'Chưa nhận phản hồi sau 2 phút. Hãy thử tải lại trang thủ công.';
        return;
      }
      window.setTimeout(tick, HEALTH_POLL_INTERVAL_MS);
    };

    window.setTimeout(tick, 1800);
  }

  function bindUpdates() {
    populateHourSelect();

    $('btn-check-ytdlp').addEventListener('click', (e) => checkUpdates(e.currentTarget));
    $('btn-check-app').addEventListener('click', (e) => checkUpdates(e.currentTarget));
    $('btn-check-pot')?.addEventListener('click', (e) => checkUpdates(e.currentTarget));

    $('btn-update-pot')?.addEventListener('click', async () => {
      const ok = await confirmDialog({
        title: 'Cập nhật bgutil-pot',
        message: 'Hệ thống sẽ tải bản bgutil-ytdlp-pot-provider mới nhất, đồng bộ cả Server Deno và Plugin Python, tự kiểm tra rồi hot-restart (~20–60 giây). Tiếp tục?',
        okText: 'Cập nhật ngay',
        okClass: 'btn--primary',
      });
      if (!ok) return;
      const btn = $('btn-update-pot');
      const resultEl = $('pot-update-result');
      setButtonLoading(btn, true, 'Đang cập nhật...');
      setAlert(resultEl, '');
      try {
        const res = await apiJson('/api/admin/updates/pot', { method: 'POST' });
        if (res && res.ok) {
          const msg = `Cập nhật bgutil-pot thành công: ${res.old_version || '?'} → ${res.new_version || 'mới nhất'}.`;
          setAlert(resultEl, msg, 'success');
          showToast(msg, 'success');
          loadUpdatesStatus();
          loadDashboard({ silent: true });
        } else {
          const msg = `Cập nhật bgutil-pot thất bại: ${(res && res.error) || 'Không rõ lỗi'}`;
          setAlert(resultEl, msg, 'danger');
          showToast(msg, 'error');
        }
      } catch (err) {
        setAlert(resultEl, `Lỗi cập nhật bgutil-pot: ${err.message}`, 'danger');
        showToast(`Lỗi cập nhật bgutil-pot: ${err.message}`, 'error');
      } finally {
        setButtonLoading(btn, false);
      }
    });

    $('btn-update-ytdlp').addEventListener('click', async () => {
      const btn = $('btn-update-ytdlp');
      const resultEl = $('ytdlp-update-result');
      setButtonLoading(btn, true, 'Đang cập nhật...');
      setAlert(resultEl, '');

      try {
        const res = await apiJson('/api/admin/updates/ytdlp', { method: 'POST' });
        if (res && res.ok) {
          const msg = `Cập nhật yt-dlp thành công: ${res.old_version || '?'} → ${res.new_version || 'mới nhất'}.`;
          setAlert(resultEl, msg, 'success');
          showToast(msg, 'success');
          loadUpdatesStatus();
          loadDashboard({ silent: true });
        } else {
          const msg = `Cập nhật yt-dlp thất bại: ${(res && res.error) || 'Không rõ lỗi'}`;
          setAlert(resultEl, msg, 'danger');
          showToast(msg, 'error');
        }
      } catch (err) {
        setAlert(resultEl, `Lỗi cập nhật yt-dlp: ${err.message}`, 'danger');
        showToast(`Lỗi cập nhật yt-dlp: ${err.message}`, 'error');
      } finally {
        setButtonLoading(btn, false);
      }
    });

    $('btn-save-auto-ytdlp').addEventListener('click', async () => {
      const btn = $('btn-save-auto-ytdlp');
      const autoUpdate = $('upd-auto-ytdlp').checked;
      const autoHour = Number($('upd-auto-hour').value) || 0;
      setButtonLoading(btn, true, 'Đang lưu...');
      try {
        await apiJson('/api/admin/settings', {
          method: 'POST',
          body: {
            auto_update_ytdlp: autoUpdate,
            auto_update_hour: autoHour,
          },
        });
        showToast('Đã lưu lịch tự cập nhật yt-dlp.', 'success');
      } catch (err) {
        showToast(`Lưu lịch thất bại: ${err.message}`, 'error');
      } finally {
        setButtonLoading(btn, false);
      }
    });

    $('btn-update-app').addEventListener('click', async () => {
      const targetVer = $('upd-app-latest').textContent || 'mới nhất';
      const ok = await confirmDialog({
        title: 'Cập nhật mã nguồn App',
        message: `Hệ thống sẽ tải phiên bản ${targetVer}, thay thế tệp thực thi và tự khởi động lại. Các luồng đang phát sẽ tạm ngắt trong vài giây. Tiếp tục?`,
        okText: 'Cập nhật ngay',
        okClass: 'btn--primary',
      });
      if (!ok) return;

      const btn = $('btn-update-app');
      const resultEl = $('app-update-result');
      setButtonLoading(btn, true, 'Đang cập nhật...');
      setAlert(resultEl, '');

      try {
        const res = await apiJson('/api/admin/updates/app', { method: 'POST' });
        if (res && res.ok) {
          if (res.restarting) {
            pollHealthAndReload(
              'Đang cập nhật & khởi động lại...',
              `Đang áp dụng phiên bản ${res.target_version || targetVer}. Trang sẽ tự tải lại khi máy chủ hoạt động trở lại.`,
              res.target_version || ''
            );
          } else {
            setAlert(resultEl, `Đã cập nhật lên ${res.target_version || targetVer}.`, 'success');
            showToast('Cập nhật App hoàn tất!', 'success');
            loadUpdatesStatus();
          }
        } else {
          const msg = `Cập nhật App thất bại: ${(res && res.error) || 'Không rõ lỗi'}`;
          setAlert(resultEl, msg, 'danger');
          showToast(msg, 'error');
        }
      } catch (err) {
        setAlert(resultEl, `Lỗi cập nhật App: ${err.message}`, 'danger');
        showToast(`Lỗi cập nhật App: ${err.message}`, 'error');
      } finally {
        setButtonLoading(btn, false);
      }
    });

    $('btn-rollback-app').addEventListener('click', async () => {
      const ok = await confirmDialog({
        title: 'Khôi phục phiên bản trước (Rollback)',
        message: 'Máy chủ sẽ quay về phiên bản đã sao lưu trước đó và tự khởi động lại. Tiếp tục?',
        okText: 'Khôi phục ngay',
        okClass: 'btn--danger',
      });
      if (!ok) return;

      const btn = $('btn-rollback-app');
      const resultEl = $('app-update-result');
      setButtonLoading(btn, true, 'Đang khôi phục...');
      setAlert(resultEl, '');

      try {
        const res = await apiJson('/api/admin/updates/rollback', { method: 'POST' });
        if (res && res.ok) {
          if (res.restarting) {
            pollHealthAndReload(
              'Đang khôi phục phiên bản trước...',
              'Máy chủ đang khởi động lại với bản trước đó. Trang sẽ tự tải lại khi sẵn sàng.'
            );
          } else {
            setAlert(resultEl, 'Đã khôi phục phiên bản trước.', 'success');
            showToast('Rollback thành công!', 'success');
            loadUpdatesStatus();
          }
        } else {
          const msg = `Khôi phục thất bại: ${(res && res.error) || 'Không rõ lỗi'}`;
          setAlert(resultEl, msg, 'danger');
          showToast(msg, 'error');
        }
      } catch (err) {
        setAlert(resultEl, `Lỗi khôi phục: ${err.message}`, 'danger');
        showToast(`Lỗi khôi phục: ${err.message}`, 'error');
      } finally {
        setButtonLoading(btn, false);
      }
    });
  }

  /* -------------------------------------------------------------------------- */
  /* Tab 6: Settings & Security                                                 */
  /* -------------------------------------------------------------------------- */

  function renderSettings(s) {
    if (!s) return;
    $('set-bridge-key').value = s.bridge_key || '';
    $('set-require-key-lan').checked = Boolean(s.require_key_on_lan);
    $('set-max-streams').value = Number(s.max_concurrent_streams) || 6;
    $('set-github-repo').value = s.github_repo || '';
    $('set-lan-url').value = s.lan_url || '';
    $('set-public-url').value = s.public_url || '';

    state.customRadios = Array.isArray(s.custom_radios)
      ? s.custom_radios.map((r) => ({
          name: r.name || '',
          url: r.url || '',
          source: r.source || '',
        }))
      : [];
    renderCustomRadiosEditor();
  }

  function syncCustomRadiosFromDom() {
    const rows = document.querySelectorAll('.radio-editor-row[data-idx]');
    const next = [];
    rows.forEach((row) => {
      next.push({
        name: row.querySelector('[data-field="name"]').value.trim(),
        url: row.querySelector('[data-field="url"]').value.trim(),
        source: row.querySelector('[data-field="source"]').value.trim(),
      });
    });
    state.customRadios = next;
  }

  function renderCustomRadiosEditor() {
    const list = $('custom-radios-list');
    if (state.customRadios.length === 0) {
      list.innerHTML = '<div class="empty-state" style="padding:18px;">Chưa có đài Radio tùy chỉnh nào. Bấm <strong>+ Thêm đài</strong> để thêm mới.</div>';
      return;
    }

    list.innerHTML = state.customRadios.map((r, i) => `
      <div class="radio-editor-row" data-idx="${i}">
        <input type="text" class="input input--sm" data-field="name" placeholder="Tên đài (VD: VOV1)" value="${escapeHtml(r.name)}">
        <input type="url" class="input input--sm mono" data-field="url" placeholder="https://.../stream.m3u8" value="${escapeHtml(r.url)}">
        <input type="text" class="input input--sm" data-field="source" placeholder="Nguồn (tùy chọn)" value="${escapeHtml(r.source)}">
        <button type="button" class="btn btn--danger-soft btn--sm" data-remove-radio="${i}" aria-label="Xóa đài">Xóa</button>
      </div>
    `).join('');
  }

  async function loadSettings() {
    try {
      const s = await apiJson('/api/admin/settings');
      state.settingsLoaded = true;
      renderSettings(s);
    } catch (err) {
      if (err.status !== 401) {
        showToast(`Không thể tải cài đặt: ${err.message}`, 'error');
      }
    }
  }

  function bindSettings() {
    $('password-form').addEventListener('submit', async (e) => {
      e.preventDefault();
      const current_password = $('pw-current').value;
      const new_password = $('pw-new').value;
      const confirm = $('pw-confirm').value;
      const btn = e.currentTarget.querySelector('button[type="submit"]');

      if (!current_password || !new_password) {
        showToast('Vui lòng nhập đầy đủ mật khẩu hiện tại và mật khẩu mới.', 'warning');
        return;
      }
      if (new_password.length < 6) {
        showToast('Mật khẩu mới phải có tối thiểu 6 ký tự.', 'warning');
        return;
      }
      if (new_password !== confirm) {
        showToast('Mật khẩu mới xác nhận không khớp.', 'warning');
        return;
      }

      setButtonLoading(btn, true, 'Đang đổi...');
      try {
        await apiJson('/api/admin/auth/password', {
          method: 'POST',
          body: { current_password, new_password },
          ignoreAuthRedirect: true,
        });
        $('pw-current').value = '';
        $('pw-new').value = '';
        $('pw-confirm').value = '';
        showToast('Đã đổi mật khẩu quản trị thành công!', 'success');
      } catch (err) {
        showToast(`Đổi mật khẩu thất bại: ${err.message}`, 'error');
      } finally {
        setButtonLoading(btn, false);
      }
    });

    $('btn-rotate-key').addEventListener('click', async () => {
      const ok = await confirmDialog({
        title: 'Tạo lại mã bảo vệ (bridge_key)',
        message: 'Mã cũ sẽ bị vô hiệu hóa ngay lập tức. Tất cả loa/robot đang kết nối qua Internet sẽ cần cập nhật lại đường dẫn mới. Bạn có chắc muốn tiếp tục?',
        okText: 'Tạo mã mới',
        okClass: 'btn--danger',
      });
      if (!ok) return;

      const btn = $('btn-rotate-key');
      setButtonLoading(btn, true, 'Đang tạo...');
      try {
        const updated = await apiJson('/api/admin/settings', {
          method: 'POST',
          body: { rotate_bridge_key: true },
        });
        renderSettings(updated);
        $('set-bridge-key').type = 'text';
        showToast('Đã tạo mã bridge_key mới! Hãy cập nhật lại cho thiết bị.', 'success');
        loadDashboard({ silent: true });
      } catch (err) {
        showToast(`Không thể tạo lại mã: ${err.message}`, 'error');
      } finally {
        setButtonLoading(btn, false);
      }
    });

    $('settings-form').addEventListener('submit', async (e) => {
      e.preventDefault();
      const maxStreams = Number($('set-max-streams').value);
      if (!Number.isInteger(maxStreams) || maxStreams < 1 || maxStreams > 32) {
        showToast('Số luồng đồng thời phải từ 1 đến 32.', 'warning');
        return;
      }

      const btn = e.currentTarget.querySelector('button[type="submit"]');
      setButtonLoading(btn, true, 'Đang lưu...');
      try {
        const updated = await apiJson('/api/admin/settings', {
          method: 'POST',
          body: {
            require_key_on_lan: $('set-require-key-lan').checked,
            max_concurrent_streams: maxStreams,
            github_repo: $('set-github-repo').value.trim(),
            lan_url: $('set-lan-url').value.trim(),
            public_url: $('set-public-url').value.trim(),
          },
        });
        renderSettings(updated);
        showToast('Đã lưu cấu hình máy chủ!', 'success');
        loadDashboard({ silent: true });
      } catch (err) {
        showToast(`Lưu cấu hình thất bại: ${err.message}`, 'error');
      } finally {
        setButtonLoading(btn, false);
      }
    });

    $('btn-add-radio').addEventListener('click', () => {
      syncCustomRadiosFromDom();
      state.customRadios.push({ name: '', url: '', source: '' });
      renderCustomRadiosEditor();
    });

    $('custom-radios-list').addEventListener('click', (e) => {
      const btn = e.target.closest('[data-remove-radio]');
      if (!btn) return;
      syncCustomRadiosFromDom();
      const idx = Number(btn.dataset.removeRadio);
      if (Number.isInteger(idx) && idx >= 0 && idx < state.customRadios.length) {
        state.customRadios.splice(idx, 1);
        renderCustomRadiosEditor();
      }
    });

    $('btn-save-radios').addEventListener('click', async () => {
      syncCustomRadiosFromDom();
      const cleaned = [];
      for (const r of state.customRadios) {
        if (!r.name && !r.url) continue;
        if (!r.name || !r.url) {
          showToast('Mỗi đài Radio cần nhập đầy đủ Tên và URL.', 'warning');
          return;
        }
        if (!safeUrl(r.url, false)) {
          showToast(`URL đài "${r.name}" phải bắt đầu bằng http:// hoặc https://`, 'warning');
          return;
        }
        cleaned.push({
          name: r.name,
          url: r.url,
          source: r.source || 'Custom',
        });
      }

      const btn = $('btn-save-radios');
      setButtonLoading(btn, true, 'Đang lưu...');
      try {
        const updated = await apiJson('/api/admin/settings', {
          method: 'POST',
          body: { custom_radios: cleaned },
        });
        renderSettings(updated);
        state.radioLoaded = false;
        showToast('Đã lưu danh sách đài Radio tùy chỉnh!', 'success');
      } catch (err) {
        showToast(`Lưu Radio thất bại: ${err.message}`, 'error');
      } finally {
        setButtonLoading(btn, false);
      }
    });
  }

  /* -------------------------------------------------------------------------- */
  /* Tab: Device Management (Device Keys + IP Clients)                          */
  /* -------------------------------------------------------------------------- */

  function startDevicesTimer() {
    stopDevicesTimer();
    state.devicesTimer = window.setInterval(() => {
      if (state.authenticated && state.activeTab === 'devices') {
        loadDevices({ silent: true });
      }
    }, 10000);
  }

  function stopDevicesTimer() {
    if (state.devicesTimer) {
      window.clearInterval(state.devicesTimer);
      state.devicesTimer = null;
    }
  }

  function formatRelativeTime(iso) {
    if (!iso) return 'Chưa có';
    const ts = Date.parse(iso);
    if (!Number.isFinite(ts)) return iso;
    const diff = Math.max(0, Math.floor((Date.now() - ts) / 1000));
    if (diff < 10) return 'Vừa xong';
    if (diff < 60) return `${diff} giây trước`;
    if (diff < 3600) return `${Math.floor(diff / 60)} phút trước`;
    if (diff < 86400) return `${Math.floor(diff / 3600)} giờ trước`;
    return new Date(ts).toLocaleString('vi-VN');
  }

  async function loadDevices({ silent = false } = {}) {
    try {
      const data = await apiJson('/api/admin/devices');
      if (!data) return;
      state.devicesLoaded = true;
      state.devicesData = data;
      renderDevices(data);
    } catch (err) {
      if (!silent) {
        showToast(`Không tải được danh sách thiết bị: ${err.message}`, 'error');
      }
    }
  }

  function isR1UserAgent(ua) {
    return /^R1\//i.test(String(ua || '').trim());
  }

  function populateR1TestTargets(data) {
    const sel = $('r1-test-target');
    if (!sel) return;
    const prevValue = sel.value || 'lan';
    const lanBase = (data && data.lan_base_url) || window.location.origin;
    const keys = (data && Array.isArray(data.keys)) ? data.keys : [];

    sel.innerHTML = '';

    const lanOpt = document.createElement('option');
    lanOpt.value = 'lan';
    lanOpt.textContent = `URL LAN mặc định (${lanBase})`;
    sel.appendChild(lanOpt);

    const globalOpt = document.createElement('option');
    globalOpt.value = 'global_key';
    globalOpt.textContent = 'Khóa chung (Bridge Key)';
    sel.appendChild(globalOpt);

    keys.forEach((k) => {
      if (!k || !k.id) return;
      const opt = document.createElement('option');
      opt.value = `device_key:${k.id}`;
      opt.textContent = `Khóa thiết bị: ${k.name || k.id}${k.enabled ? '' : ' (Đang tắt)'}`;
      sel.appendChild(opt);
    });

    const stillExists = Array.from(sel.options).some((opt) => opt.value === prevValue);
    sel.value = stillExists ? prevValue : 'lan';
  }

  function renderR1SelfTestResult(report) {
    const box = $('r1-selftest-result');
    if (!box || !report) return;

    const overallRaw = String(report.overall || (report.ok ? 'pass' : 'fail')).toLowerCase();
    const overall = (overallRaw === 'pass' || overallRaw === 'warn' || overallRaw === 'fail') ? overallRaw : 'fail';
    const overallLabel = overall === 'pass' ? 'TƯƠNG THÍCH TỐT' : overall === 'warn' ? 'CẢNH BÁO ĐỘ TRỄ' : 'CHƯA ĐẠT';
    const overallBadgeClass = overall === 'pass' ? 'badge--success' : overall === 'warn' ? 'badge--warning' : 'badge--danger';
    const timeoutMs = Number(report.r1_timeout_ms) > 0 ? Number(report.r1_timeout_ms) : 10000;
    const totalMs = Number(report.total_ms) || 0;
    const testedUrl = String(report.tested_url || '');
    const targetLabel = String(report.target_label || '');
    const videoTitle = String(report.video_title || '');
    const videoId = String(report.video_id || '');
    const summaryText = String(report.summary || '');
    const steps = Array.isArray(report.steps) ? report.steps : [];

    const latencyTone = (ms) => {
      const n = Number(ms) || 0;
      if (n >= timeoutMs) return 'r1-metric--danger';
      if (n >= timeoutMs * 0.7) return 'r1-metric--warn';
      return '';
    };

    const stepsHtml = steps.map((step) => {
      const stRaw = String(step.status || 'skip').toLowerCase();
      const st = (stRaw === 'pass' || stRaw === 'warn' || stRaw === 'fail' || stRaw === 'skip') ? stRaw : 'skip';
      const stBadgeMap = {
        pass: { cls: 'badge--success', label: 'Đạt' },
        warn: { cls: 'badge--warning', label: 'Cảnh báo' },
        fail: { cls: 'badge--danger', label: 'Lỗi' },
        skip: { cls: 'badge--neutral', label: 'Bỏ qua' },
      };
      const stMeta = stBadgeMap[st];
      const httpCode = Number(step.http_status) || 0;
      const durMs = Number(step.duration_ms) || 0;
      const ttfbMs = Number(step.ttfb_ms) || 0;
      const bytesRead = Number(step.bytes_read) || 0;
      const isStreamStep = step.id === 'stream_mp3' || step.id === 'proxy_mp3';

      const metrics = [];
      if (httpCode > 0) {
        const httpCls = httpCode >= 400 ? 'r1-metric--danger' : httpCode >= 300 ? 'r1-metric--warn' : '';
        metrics.push(`<span class="r1-metric mono ${httpCls}">HTTP ${httpCode}</span>`);
      }
      if (st !== 'skip' || durMs > 0) {
        metrics.push(`<span class="r1-metric mono ${latencyTone(durMs)}">${durMs} ms</span>`);
      }
      if (isStreamStep && ttfbMs > 0) {
        metrics.push(`<span class="r1-metric mono ${latencyTone(ttfbMs)}">TTFB ${ttfbMs} ms</span>`);
      }
      if (bytesRead > 0) {
        metrics.push(`<span class="r1-metric mono">${escapeHtml(formatBytes(bytesRead))}</span>`);
      }

      const detailHtml = step.detail
        ? `<div class="r1-step-detail">${escapeHtml(step.detail)}</div>`
        : '';
      const hintHtml = step.hint
        ? `<div class="r1-step-hint"><strong>Gợi ý:</strong> ${escapeHtml(step.hint)}</div>`
        : '';

      return `
        <div class="r1-step-row r1-step-row--${st}">
          <div class="r1-step-head">
            <div class="r1-step-title-group">
              <span class="badge ${stMeta.cls}">${stMeta.label}</span>
              <span class="r1-step-name">${escapeHtml(step.name || step.id || 'Bước kiểm thử')}</span>
              ${step.endpoint ? `<code class="r1-endpoint mono">${escapeHtml(step.endpoint)}</code>` : ''}
            </div>
            <div class="r1-step-metrics">${metrics.join('')}</div>
          </div>
          ${detailHtml}
          ${hintHtml}
        </div>
      `;
    }).join('');

    const urlRowHtml = testedUrl ? `
      <div class="r1-summary-url">
        <span class="muted small">URL:</span>
        <code class="mono">${escapeHtml(testedUrl)}</code>
        <button type="button" class="btn btn--ghost btn--sm" data-copy-url="${escapeHtml(testedUrl)}">Sao chép</button>
      </div>
    ` : '';

    const videoMetaHtml = (videoTitle || videoId) ? `
      <div class="r1-summary-meta">
        <span>Bài kiểm thử: <strong>${escapeHtml(videoTitle || videoId)}</strong>${videoTitle && videoId ? ` <code class="mono">${escapeHtml(videoId)}</code>` : ''}</span>
      </div>
    ` : '';

    box.className = 'r1-selftest-result';
    box.innerHTML = `
      <div class="r1-summary-banner r1-summary-banner--${overall}">
        <div class="r1-summary-top">
          <div class="r1-summary-title-row">
            <span class="badge ${overallBadgeClass}">${overallLabel}</span>
            ${targetLabel ? `<strong class="r1-summary-target">${escapeHtml(targetLabel)}</strong>` : ''}
          </div>
          <div class="r1-summary-timing mono">
            Tổng: <strong>${totalMs} ms</strong> · Ngưỡng R1: ${timeoutMs} ms
          </div>
        </div>
        ${summaryText ? `<p class="r1-summary-text">${escapeHtml(summaryText)}</p>` : ''}
        ${urlRowHtml}
        ${videoMetaHtml}
      </div>
      <div class="r1-step-list">${stepsHtml}</div>
    `;
  }

  async function runR1SelfTest() {
    if (state.r1SelfTestRunning) return;
    const btn = $('btn-r1-selftest');
    const resultBox = $('r1-selftest-result');
    const targetRaw = ($('r1-test-target') && $('r1-test-target').value) || 'lan';
    const query = (($('r1-test-query') && $('r1-test-query').value) || '').trim() || 'nhạc trẻ';
    const includeProxy = Boolean($('r1-test-proxy') && $('r1-test-proxy').checked);

    let target = 'lan';
    let keyId = '';
    if (targetRaw === 'global_key') {
      target = 'global_key';
    } else if (targetRaw.startsWith('device_key:')) {
      target = 'device_key';
      keyId = targetRaw.slice('device_key:'.length);
    }

    state.r1SelfTestRunning = true;
    setButtonLoading(btn, true, 'Đang kiểm thử...');
    if (resultBox) {
      resultBox.className = 'r1-selftest-result';
      resultBox.innerHTML = `
        <div class="r1-loading-box" role="status">
          <span class="spinner spinner--sm" aria-hidden="true"></span>
          <span>Đang giả lập Loa R1 kiểm tra 5 bước API...</span>
        </div>
      `;
    }

    try {
      const report = await apiJson('/api/admin/devices/selftest', {
        method: 'POST',
        body: {
          target,
          key_id: keyId,
          query,
          include_proxy: includeProxy,
        },
      });
      renderR1SelfTestResult(report);
      if (report && report.overall === 'pass') {
        showToast('Kiểm thử Loa R1 đạt tất cả các bước!', 'success');
      } else if (report && report.overall === 'warn') {
        showToast('Kiểm thử hoàn tất có cảnh báo độ trễ.', 'warning');
      } else {
        showToast('Kiểm thử phát hiện lỗi tương thích Loa R1.', 'error');
      }
    } catch (err) {
      const errMsg = err && err.status === 409
        ? 'Đang có một phiên kiểm thử khác chạy, vui lòng chờ hoàn tất rồi thử lại.'
        : (err && err.message) || 'Không thể chạy kiểm thử Loa R1.';
      if (resultBox) {
        resultBox.className = 'r1-selftest-result';
        resultBox.innerHTML = `
          <div class="r1-summary-banner r1-summary-banner--fail" role="alert">
            <div class="r1-summary-top">
              <div class="r1-summary-title-row">
                <span class="badge badge--danger">LỖI KIỂM THỬ</span>
                <strong class="r1-summary-target">${err && err.status === 409 ? 'Hệ thống đang bận' : 'Không hoàn thành kiểm thử'}</strong>
              </div>
            </div>
            <p class="r1-summary-text">${escapeHtml(errMsg)}</p>
          </div>
        `;
      }
      showToast(errMsg, err && err.status === 409 ? 'warning' : 'error');
    } finally {
      state.r1SelfTestRunning = false;
      setButtonLoading(btn, false);
    }
  }

  function renderDevices(data) {
    const activeCount = Number(data.active_clients) || 0;
    const pendingCount = Number(data.pending_count) || 0;
    const blockedCount = Number(data.blocked_count) || 0;
    const approvalMode = Boolean(data.require_device_approval);
    $('dev-require-approval').checked = approvalMode;
    $('dev-stat-active').textContent = `Đang phát: ${activeCount}`;
    const pendingBadge = $('dev-stat-pending');
    pendingBadge.textContent = `Chờ duyệt: ${pendingCount}`;
    pendingBadge.classList.toggle('hidden', pendingCount === 0);
    $('dev-stat-blocked').textContent = `Đã chặn: ${blockedCount}`;
    const devBadge = $('nav-devices-badge');
    if (devBadge) {
      if (pendingCount > 0) {
        devBadge.textContent = `${pendingCount}!`;
        devBadge.className = 'badge badge--warning';
      } else if (activeCount > 0) {
        devBadge.textContent = String(activeCount);
        devBadge.className = 'badge badge--accent';
      } else {
        devBadge.classList.add('hidden');
      }
    }

    const clients = Array.isArray(data.clients) ? data.clients : [];
    const pendingClients = clients.filter((c) => c.pending && !c.blocked && !c.approved);
    const pendingCard = $('dev-pending-card');
    const pendingList = $('dev-pending-list');
    pendingCard.classList.toggle('hidden', pendingClients.length === 0);
    if (pendingClients.length > 0) {
      pendingList.innerHTML = pendingClients.map((c) => `
        <div class="dev-item dev-item--pending">
          <div class="dev-item-head">
            <div class="dev-item-title-wrap">
              <div class="dev-item-title-row">
                <span class="dev-item-title">${escapeHtml(c.name || c.ip)}</span>
                <span class="badge badge--neutral mono">${escapeHtml(c.ip)}</span>
                ${(c.is_r1 || isR1UserAgent(c.user_agent)) ? '<span class="badge badge--r1">Loa R1</span>' : ''}
                <span class="badge badge--warning">Chờ duyệt</span>
              </div>
              <div class="dev-item-meta">
                <span>Yêu cầu gần nhất: <code class="mono">${escapeHtml(c.last_action || '--')}</code></span>
                ${c.last_track ? `<span>Nội dung: <strong>${escapeHtml(c.last_track)}</strong></span>` : ''}
                <span>Lúc: ${escapeHtml(formatRelativeTime(c.last_seen))}</span>
              </div>
              ${c.user_agent ? `<div class="dev-item-meta"><span>UA: <span class="mono">${escapeHtml(c.user_agent)}</span></span></div>` : ''}
            </div>
            <div class="dev-actions">
              <button type="button" class="btn btn--primary btn--sm" data-dev-action="approve-client" data-ip="${escapeHtml(c.ip)}" data-approved="1">Chấp nhận</button>
              <button type="button" class="btn btn--danger-soft btn--sm" data-dev-action="toggle-block" data-ip="${escapeHtml(c.ip)}" data-blocked="0">Chặn IP</button>
            </div>
          </div>
        </div>`).join('');
    } else {
      pendingList.innerHTML = '';
    }

    const lanBase = data.lan_base_url || window.location.origin;
    const extBase = data.external_base_url || 'https://<your-domain>';
    const keys = Array.isArray(data.keys) ? data.keys : [];
    const keysEl = $('dev-keys-list');

    if (keys.length === 0) {
      keysEl.innerHTML = '<div class="muted small">Chưa có khóa thiết bị riêng nào. Tạo khóa mới để gán riêng cho từng loa Phicomm R1 hoặc robot Xiaozhi.</div>';
    } else {
      keysEl.innerHTML = keys.map((k) => {
        const lanUrl = `${lanBase}/k/${k.key}`;
        const extUrl = `${extBase}/k/${k.key}`;
        const isPlaying = (Number(k.active_streams) || 0) > 0;
        let statusBadge = '<span class="badge badge--success">Hoạt động</span>';
        if (!k.enabled) statusBadge = '<span class="badge badge--danger">Đã tắt</span>';
        else if (isPlaying) statusBadge = `<span class="badge badge--accent">Đang phát (${Number(k.active_streams)})</span>`;
        const limitLabel = (Number(k.max_streams) || 0) > 0 ? `${Number(k.max_streams)} luồng` : 'Theo cấu hình chung';
        const trackText = k.current_track || k.last_track || 'Chưa phát bài nào';
        const maskedKey = k.key && k.key.length > 8 ? `${k.key.slice(0, 4)}••••${k.key.slice(-4)}` : '••••';
        return `
          <div class="dev-item ${k.enabled ? '' : 'dev-item--disabled'}" data-key-id="${escapeHtml(k.id)}">
            <div class="dev-item-head">
              <div class="dev-item-title-wrap">
                <div class="dev-item-title-row">
                  <span class="dev-item-title">${escapeHtml(k.name)}</span>
                  ${statusBadge}
                  <span class="badge badge--neutral">${escapeHtml(limitLabel)}</span>
                </div>
                <div class="dev-item-meta">
                  <span>Mã: <code class="mono">${escapeHtml(maskedKey)}</code></span>
                  <span>Lượt phát: <strong>${Number(k.play_count) || 0}</strong></span>
                  <span>IP gần nhất: <span class="mono">${escapeHtml(k.last_ip || '--')}</span></span>
                  <span>Hoạt động: ${escapeHtml(formatRelativeTime(k.last_seen))}</span>
                </div>
                <div class="dev-item-meta">
                  <span>${isPlaying ? 'Đang nghe' : 'Gần nhất'}: <strong>${escapeHtml(trackText)}</strong></span>
                </div>
              </div>
              <div class="dev-actions">
                <button type="button" class="btn btn--secondary btn--sm" data-dev-action="copy-lan" data-url="${escapeHtml(lanUrl)}">Copy URL LAN</button>
                <button type="button" class="btn btn--ghost btn--sm" data-dev-action="copy-ext" data-url="${escapeHtml(extUrl)}">Copy URL ngoài</button>
                <button type="button" class="btn btn--ghost btn--sm" data-dev-action="toggle-key" data-id="${escapeHtml(k.id)}" data-enabled="${k.enabled ? '1' : '0'}">${k.enabled ? 'Tắt' : 'Bật'}</button>
                <button type="button" class="btn btn--ghost btn--sm" data-dev-action="edit-key" data-id="${escapeHtml(k.id)}">Sửa</button>
                <button type="button" class="btn btn--ghost btn--sm" data-dev-action="rotate-key" data-id="${escapeHtml(k.id)}" data-name="${escapeHtml(k.name)}">Đổi mã</button>
                <button type="button" class="btn btn--danger-soft btn--sm" data-dev-action="delete-key" data-id="${escapeHtml(k.id)}" data-name="${escapeHtml(k.name)}">Xóa</button>
              </div>
            </div>
            <div class="dev-url-box">
              <span class="muted">Loa LAN:</span>
              <code class="mono">${escapeHtml(lanUrl)}</code>
            </div>
          </div>`;
      }).join('');
    }

    const clientsEl = $('dev-clients-list');

    if (clients.length === 0) {
      clientsEl.innerHTML = '<div class="muted small">Chưa có thiết bị nào kết nối tới máy chủ.</div>';
    } else {
      clientsEl.innerHTML = clients.map((c) => {
        const isPlaying = (Number(c.active_streams) || 0) > 0;
        let statusBadge = '<span class="badge badge--neutral">Chờ</span>';
        if (c.blocked) statusBadge = '<span class="badge badge--danger">Đã chặn</span>';
        else if (c.pending && !c.approved) statusBadge = '<span class="badge badge--warning">Chờ duyệt</span>';
        else if (isPlaying) statusBadge = `<span class="badge badge--accent">Đang phát (${Number(c.active_streams)})</span>`;
        else if (c.approved) statusBadge = '<span class="badge badge--success">Đã duyệt</span>';
        const displayTitle = c.name || c.device_name || c.ip;
        const trackText = c.current_track || c.last_track || '--';
        let approveBtn = '';
        if (!c.blocked && !c.approved && (c.pending || approvalMode)) {
          approveBtn = `<button type="button" class="btn btn--primary btn--sm" data-dev-action="approve-client" data-ip="${escapeHtml(c.ip)}" data-approved="1">Chấp nhận</button>`;
        } else if (!c.blocked && c.approved && approvalMode) {
          approveBtn = `<button type="button" class="btn btn--ghost btn--sm" data-dev-action="approve-client" data-ip="${escapeHtml(c.ip)}" data-approved="0">Thu hồi duyệt</button>`;
        }
        return `
          <div class="dev-item ${c.blocked ? 'dev-item--blocked' : (c.pending && !c.approved ? 'dev-item--pending' : '')}">
            <div class="dev-item-head">
              <div class="dev-item-title-wrap">
                <div class="dev-item-title-row">
                  <span class="dev-item-title">${escapeHtml(displayTitle)}</span>
                  <span class="badge badge--neutral mono">${escapeHtml(c.ip)}</span>
                  ${(c.is_r1 || isR1UserAgent(c.user_agent)) ? '<span class="badge badge--r1">Loa R1</span>' : ''}
                  ${c.device_name ? `<span class="badge badge--accent">Khóa: ${escapeHtml(c.device_name)}</span>` : ''}
                  ${statusBadge}
                </div>
                <div class="dev-item-meta">
                  <span>Lượt phát: <strong>${Number(c.play_count) || 0}</strong></span>
                  <span>Hành động: <span class="mono">${escapeHtml(c.last_action || '--')}</span></span>
                  <span>Hoạt động: ${escapeHtml(formatRelativeTime(c.last_seen))}</span>
                </div>
                <div class="dev-item-meta">
                  <span>${isPlaying ? 'Đang nghe' : 'Gần nhất'}: <strong>${escapeHtml(trackText)}</strong></span>
                  ${c.user_agent ? `<span>UA: <span class="mono">${escapeHtml(c.user_agent)}</span></span>` : ''}
                </div>
              </div>
              <div class="dev-actions">
                ${approveBtn}
                <button type="button" class="btn btn--secondary btn--sm" data-dev-action="label-client" data-ip="${escapeHtml(c.ip)}" data-name="${escapeHtml(c.name || '')}">Đặt tên</button>
                <button type="button" class="btn ${c.blocked ? 'btn--primary' : 'btn--danger-soft'} btn--sm" data-dev-action="toggle-block" data-ip="${escapeHtml(c.ip)}" data-blocked="${c.blocked ? '1' : '0'}">${c.blocked ? 'Mở chặn' : 'Chặn IP'}</button>
                <button type="button" class="btn btn--ghost btn--sm" data-dev-action="delete-client" data-ip="${escapeHtml(c.ip)}">Xóa</button>
              </div>
            </div>
          </div>`;
      }).join('');
    }

    populateR1TestTargets(data);
  }

  function openEditKeyModal(id) {
    const keys = (state.devicesData && Array.isArray(state.devicesData.keys)) ? state.devicesData.keys : [];
    const target = keys.find((k) => k.id === id);
    if (!target) return;
    state.editKeyTargetId = id;
    $('dev-key-edit-name').value = target.name || '';
    $('dev-key-edit-max').value = String(Number(target.max_streams) || 0);
    $('device-key-modal').classList.remove('hidden');
    window.setTimeout(() => $('dev-key-edit-name').focus(), 40);
  }

  function closeEditKeyModal() {
    state.editKeyTargetId = null;
    $('device-key-modal').classList.add('hidden');
  }

  function openEditClientModal(ip, name) {
    state.editClientTargetIP = ip;
    $('dev-client-edit-ip').textContent = `IP: ${ip}`;
    $('dev-client-edit-name').value = name || '';
    $('device-client-modal').classList.remove('hidden');
    window.setTimeout(() => $('dev-client-edit-name').focus(), 40);
  }

  function closeEditClientModal() {
    state.editClientTargetIP = null;
    $('device-client-modal').classList.add('hidden');
  }

  function bindDevices() {
    $('btn-devices-refresh').addEventListener('click', () => loadDevices());

    const selftestForm = $('r1-selftest-form');
    if (selftestForm) {
      selftestForm.addEventListener('submit', (e) => {
        e.preventDefault();
        runR1SelfTest();
      });
    }

    const selftestResult = $('r1-selftest-result');
    if (selftestResult) {
      selftestResult.addEventListener('click', async (e) => {
        const copyBtn = e.target.closest('[data-copy-url]');
        if (!copyBtn) return;
        const ok = await copyToClipboard(copyBtn.dataset.copyUrl || '');
        showToast(ok ? 'Đã sao chép URL kiểm thử!' : 'Không thể sao chép tự động.', ok ? 'success' : 'warning');
      });
    }

    $('dev-require-approval').addEventListener('change', async (e) => {
      const enabled = e.target.checked;
      try {
        await apiJson('/api/admin/settings', {
          method: 'POST',
          body: { require_device_approval: enabled },
        });
        showToast(enabled ? 'Đã bật chế độ duyệt thiết bị mới.' : 'Đã tắt chế độ duyệt thiết bị mới.', 'success');
        await loadDevices({ silent: true });
      } catch (err) {
        e.target.checked = !enabled;
        showToast(`Lưu cài đặt thất bại: ${err.message}`, 'error');
      }
    });

    const handleClientAction = async (e) => {
      const btn = e.target.closest('[data-dev-action]');
      if (!btn) return;
      const action = btn.dataset.devAction;
      const ip = btn.dataset.ip;
      if (action === 'approve-client') {
        const approve = btn.dataset.approved === '1';
        try {
          await apiJson('/api/admin/devices/client', {
            method: 'POST',
            body: { ip, approved: approve },
          });
          showToast(approve ? `Đã chấp nhận thiết bị ${ip}!` : `Đã thu hồi quyền của IP ${ip}.`, 'success');
          await loadDevices({ silent: true });
        } catch (err) {
          showToast(`Thao tác thất bại: ${err.message}`, 'error');
        }
        return;
      }
      if (action === 'label-client') {
        openEditClientModal(ip, btn.dataset.name || '');
        return;
      }
      if (action === 'toggle-block') {
        const nextBlocked = btn.dataset.blocked !== '1';
        if (nextBlocked) {
          const confirmed = await confirmDialog({
            title: 'Chặn thiết bị theo IP',
            message: `Chặn mọi yêu cầu phát nhạc/tìm kiếm từ IP ${ip}?`,
            okText: 'Chặn IP',
          });
          if (!confirmed) return;
        }
        try {
          await apiJson('/api/admin/devices/client', {
            method: 'POST',
            body: { ip, blocked: nextBlocked },
          });
          showToast(nextBlocked ? `Đã chặn IP ${ip}.` : `Đã mở chặn IP ${ip}.`, 'success');
          await loadDevices({ silent: true });
        } catch (err) {
          showToast(`Thao tác thất bại: ${err.message}`, 'error');
        }
        return;
      }
      if (action === 'delete-client') {
        const confirmed = await confirmDialog({
          title: 'Xóa lịch sử thiết bị',
          message: `Xóa bản ghi IP ${ip} khỏi danh sách?`,
          okText: 'Xóa',
        });
        if (!confirmed) return;
        try {
          await apiJson(`/api/admin/devices/client?ip=${encodeURIComponent(ip)}`, {
            method: 'DELETE',
          });
          showToast(`Đã xóa bản ghi IP ${ip}.`, 'success');
          await loadDevices({ silent: true });
        } catch (err) {
          showToast(`Xóa thất bại: ${err.message}`, 'error');
        }
      }
    };

    $('dev-pending-list').addEventListener('click', handleClientAction);
    $('dev-clients-list').addEventListener('click', handleClientAction);

    $('dev-key-create-form').addEventListener('submit', async (e) => {
      e.preventDefault();
      const name = $('dev-key-name').value.trim();
      const maxStreams = Math.max(0, Math.min(16, Number($('dev-key-max').value) || 0));
      if (!name) {
        showToast('Vui lòng nhập tên thiết bị.', 'warning');
        return;
      }
      const btn = $('btn-dev-key-create');
      setButtonLoading(btn, true, 'Đang tạo...');
      try {
        await apiJson('/api/admin/devices/keys', {
          method: 'POST',
          body: { name, max_streams: maxStreams },
        });
        $('dev-key-name').value = '';
        $('dev-key-max').value = '0';
        showToast(`Đã tạo khóa thiết bị "${name}"!`, 'success');
        await loadDevices();
      } catch (err) {
        showToast(`Tạo khóa thất bại: ${err.message}`, 'error');
      } finally {
        setButtonLoading(btn, false);
      }
    });

    $('dev-keys-list').addEventListener('click', async (e) => {
      const btn = e.target.closest('[data-dev-action]');
      if (!btn) return;
      const action = btn.dataset.devAction;
      if (action === 'copy-lan' || action === 'copy-ext') {
        const ok = await copyToClipboard(btn.dataset.url || '');
        showToast(ok ? 'Đã sao chép đường dẫn thiết bị!' : 'Không thể sao chép tự động.', ok ? 'success' : 'warning');
        return;
      }
      if (action === 'edit-key') {
        openEditKeyModal(btn.dataset.id);
        return;
      }
      if (action === 'toggle-key') {
        const enabled = btn.dataset.enabled !== '1';
        try {
          await apiJson('/api/admin/devices/keys/update', {
            method: 'POST',
            body: { id: btn.dataset.id, enabled },
          });
          showToast(enabled ? 'Đã bật khóa thiết bị.' : 'Đã tắt khóa thiết bị.', 'success');
          await loadDevices({ silent: true });
        } catch (err) {
          showToast(`Thao tác thất bại: ${err.message}`, 'error');
        }
        return;
      }
      if (action === 'rotate-key') {
        const confirmed = await confirmDialog({
          title: 'Đổi mã khóa thiết bị',
          message: `Đổi mã mới cho "${btn.dataset.name}"? Đường dẫn cũ trên thiết bị sẽ ngừng hoạt động ngay.`,
          okText: 'Đổi mã',
        });
        if (!confirmed) return;
        try {
          await apiJson('/api/admin/devices/keys/update', {
            method: 'POST',
            body: { id: btn.dataset.id, rotate_key: true },
          });
          showToast('Đã đổi mã khóa thiết bị mới!', 'success');
          await loadDevices({ silent: true });
        } catch (err) {
          showToast(`Đổi mã thất bại: ${err.message}`, 'error');
        }
        return;
      }
      if (action === 'delete-key') {
        const confirmed = await confirmDialog({
          title: 'Xóa khóa thiết bị',
          message: `Bạn chắc chắn muốn xóa khóa "${btn.dataset.name}"?`,
          okText: 'Xóa khóa',
        });
        if (!confirmed) return;
        try {
          await apiJson(`/api/admin/devices/keys?id=${encodeURIComponent(btn.dataset.id)}`, {
            method: 'DELETE',
          });
          showToast('Đã xóa khóa thiết bị.', 'success');
          await loadDevices({ silent: true });
        } catch (err) {
          showToast(`Xóa khóa thất bại: ${err.message}`, 'error');
        }
      }
    });

    $('device-key-modal-cancel').addEventListener('click', closeEditKeyModal);
    $('device-key-modal').addEventListener('click', (e) => {
      if (e.target === $('device-key-modal')) closeEditKeyModal();
    });
    $('device-key-modal-form').addEventListener('submit', async (e) => {
      e.preventDefault();
      if (!state.editKeyTargetId) return;
      const name = $('dev-key-edit-name').value.trim();
      const maxStreams = Math.max(0, Math.min(16, Number($('dev-key-edit-max').value) || 0));
      if (!name) {
        showToast('Tên thiết bị không được để trống.', 'warning');
        return;
      }
      try {
        await apiJson('/api/admin/devices/keys/update', {
          method: 'POST',
          body: { id: state.editKeyTargetId, name, max_streams: maxStreams },
        });
        closeEditKeyModal();
        showToast('Đã cập nhật khóa thiết bị!', 'success');
        await loadDevices({ silent: true });
      } catch (err) {
        showToast(`Cập nhật thất bại: ${err.message}`, 'error');
      }
    });

    $('device-client-modal-cancel').addEventListener('click', closeEditClientModal);
    $('device-client-modal').addEventListener('click', (e) => {
      if (e.target === $('device-client-modal')) closeEditClientModal();
    });
    $('device-client-modal-form').addEventListener('submit', async (e) => {
      e.preventDefault();
      if (!state.editClientTargetIP) return;
      const ip = state.editClientTargetIP;
      const name = $('dev-client-edit-name').value.trim();
      try {
        await apiJson('/api/admin/devices/client', {
          method: 'POST',
          body: { ip, name },
        });
        closeEditClientModal();
        showToast(`Đã lưu tên cho IP ${ip}!`, 'success');
        await loadDevices({ silent: true });
      } catch (err) {
        showToast(`Lưu tên thất bại: ${err.message}`, 'error');
      }
    });
  }

  /* -------------------------------------------------------------------------- */
  /* Media Hub: Offline Videos, Downloader 1K/2K/4K & Local Save                */
  /* -------------------------------------------------------------------------- */

  function switchLibSubTab(sub) {
    state.libSubTab = sub === 'video' ? 'video' : 'music';
    document.querySelectorAll('[data-lib-subtab]').forEach((btn) => {
      btn.classList.toggle('active', btn.dataset.libSubtab === state.libSubTab);
    });
    $('lib-subpanel-music')?.classList.toggle('hidden', state.libSubTab !== 'music');
    $('lib-subpanel-video')?.classList.toggle('hidden', state.libSubTab !== 'video');
    if (state.libSubTab === 'video') {
      loadDownloadJobs();
      if (!state.videoLoaded) loadVideoLibrary(state.videoQuery);
    } else if (!state.musicLoaded) {
      loadMusicLibrary(state.musicQuery);
    }
  }

  function saveModeToFlags(mode) {
    if (mode === 'both') return { auto_browser: true, delete_after: false };
    if (mode === 'local') return { auto_browser: true, delete_after: true };
    return { auto_browser: false, delete_after: false };
  }

  function triggerBrowserDownload(url) {
    const a = document.createElement('a');
    a.href = url;
    a.rel = 'noopener';
    a.style.display = 'none';
    document.body.appendChild(a);
    a.click();
    window.setTimeout(() => a.remove(), 2000);
  }

  async function loadVideoLibrary(query = '') {
    state.videoQuery = String(query || '').trim();
    const tbody = $('vid-table-body');
    if (!tbody) return;
    tbody.innerHTML = '<tr><td colspan="4" class="table-empty">Đang tải danh sách video...</td></tr>';
    try {
      const path = state.videoQuery
        ? `/api/admin/videos?q=${encodeURIComponent(state.videoQuery)}`
        : '/api/admin/videos';
      const data = await apiJson(path);
      state.videoLoaded = true;
      const items = Array.isArray(data && data.items) ? data.items : [];
      state.videoItems = items;
      $('vid-total-count').textContent = String((data && data.total_count) ?? items.length);
      $('vid-total-bytes').textContent = formatBytes((data && data.total_bytes) ?? 0);
      if (items.length === 0) {
        tbody.innerHTML = '<tr><td colspan="4" class="table-empty">Chưa có video nào trong kho offline.</td></tr>';
        return;
      }
      tbody.innerHTML = items.map((item, idx) => `
        <tr data-video-index="${idx}">
          <td><strong>${escapeHtml(item.title || item.id || '')}</strong></td>
          <td class="col-num mono">${escapeHtml(formatBytes(item.size))}</td>
          <td class="muted small">${escapeHtml(formatDateTime(item.mtime))}</td>
          <td class="col-actions">
            <div class="table-actions">
              <button type="button" class="btn btn--primary btn--sm" data-vid-action="play">Xem</button>
              <a class="btn btn--ghost btn--sm" href="/api/admin/media/download?scope=video&f=${encodeURIComponent(item.id)}" title="Lưu về máy local">Tải</a>
              <button type="button" class="btn btn--ghost btn--sm" data-vid-action="playlist">+ PL</button>
              <button type="button" class="btn btn--ghost btn--sm" data-vid-action="rename">Đổi tên</button>
              <button type="button" class="btn btn--danger-soft btn--sm" data-vid-action="delete">Xóa</button>
            </div>
          </td>
        </tr>
      `).join('');
    } catch (err) {
      if (err.status !== 401) {
        tbody.innerHTML = `<tr><td colspan="4" class="table-empty text-danger">Lỗi tải kho video: ${escapeHtml(err.message)}</td></tr>`;
      }
    }
  }

  function renderDownloadJobs() {
    const list = $('dl-jobs-list');
    const badge = $('dl-active-badge');
    const navBadge = $('nav-dl-badge');
    if (!list) return;

    const jobs = state.dlJobs || [];
    const activeCount = jobs.filter((j) => j.status === 'queued' || j.status === 'downloading' || j.status === 'merging').length;
    if (badge) {
      badge.textContent = `${activeCount} đang tải`;
      badge.className = activeCount > 0 ? 'badge badge--accent' : 'badge badge--neutral';
    }
    if (navBadge) {
      navBadge.textContent = String(activeCount);
      navBadge.classList.toggle('hidden', activeCount <= 0);
    }

    if (jobs.length === 0) {
      list.innerHTML = '<div class="empty-state"><p>Chưa có tác vụ tải nào.</p></div>';
      return;
    }

    const statusBadge = (st) => {
      if (st === 'done') return '<span class="badge badge--success">Hoàn tất</span>';
      if (st === 'error') return '<span class="badge badge--danger">Lỗi</span>';
      if (st === 'canceled') return '<span class="badge badge--neutral">Đã hủy</span>';
      if (st === 'merging') return '<span class="badge badge--warning">Đang ghép...</span>';
      if (st === 'downloading') return '<span class="badge badge--accent">Đang tải</span>';
      return '<span class="badge badge--neutral">Đang chờ</span>';
    };

    list.innerHTML = jobs.map((j) => {
      const pct = Math.min(100, Math.max(0, Number(j.progress) || 0));
      const isActive = j.status === 'queued' || j.status === 'downloading' || j.status === 'merging';
      const metaParts = [j.quality.toUpperCase(), j.target === 'music' ? 'Kho nhạc MP3' : 'Kho Video'];
      if (j.speed) metaParts.push(j.speed);
      if (j.eta) metaParts.push(`ETA ${j.eta}`);
      if (j.file_size > 0) metaParts.push(formatBytes(j.file_size));
      if (j.delete_after) metaParts.push('Tự xóa NAS sau khi tải về máy');
      const dlHref = `/api/admin/downloads/file?id=${encodeURIComponent(j.id)}${j.delete_after ? '&delete=1' : ''}`;
      return `
        <div class="dl-job-card" data-job-id="${escapeHtml(j.id)}">
          <div class="dl-job-top">
            <div class="dl-job-title" title="${escapeHtml(j.title || '')}">${escapeHtml(j.title || j.video_id || j.url)}</div>
            ${statusBadge(j.status)}
          </div>
          ${isActive ? `<div class="progress-track"><div class="progress-fill" style="width:${pct.toFixed(1)}%"></div></div>` : ''}
          <div class="dl-job-meta">
            <span class="mono">${pct.toFixed(0)}%</span>
            <span>${escapeHtml(metaParts.join(' · '))}</span>
          </div>
          ${j.error ? `<div class="dl-job-error">${escapeHtml(j.error)}</div>` : ''}
          <div class="btn-row mt-8">
            ${isActive ? `<button type="button" class="btn btn--danger-soft btn--sm" data-dl-cancel="${escapeHtml(j.id)}">Hủy</button>` : ''}
            ${j.status === 'done' && !j.delete_after ? `<button type="button" class="btn btn--primary btn--sm" data-dl-play="${escapeHtml(j.id)}">${j.target === 'music' ? 'Nghe' : 'Xem'}</button>` : ''}
            ${j.status === 'done' ? `<a class="btn btn--secondary btn--sm" href="${dlHref}">Lưu về máy</a>` : ''}
          </div>
        </div>
      `;
    }).join('');
  }

  function startDownloadPolling() {
    if (state.dlPollTimer) return;
    state.dlPollTimer = window.setInterval(() => {
      loadDownloadJobs(true);
    }, 2000);
  }

  function stopDownloadPolling() {
    if (state.dlPollTimer) {
      window.clearInterval(state.dlPollTimer);
      state.dlPollTimer = null;
    }
  }

  async function loadDownloadJobs(silent = false) {
    try {
      const data = await apiJson('/api/admin/downloads');
      const prevMap = {};
      (state.dlJobs || []).forEach((j) => { prevMap[j.id] = j.status; });
      const jobs = Array.isArray(data && data.jobs) ? data.jobs : [];
      state.dlJobs = jobs;

      let shouldRefreshMusic = false;
      let shouldRefreshVideo = false;
      jobs.forEach((j) => {
        if (j.status === 'done' && prevMap[j.id] && prevMap[j.id] !== 'done') {
          if (j.target === 'music') shouldRefreshMusic = true;
          else shouldRefreshVideo = true;
          if (j.auto_browser && !state.dlAutoTriggered[j.id]) {
            state.dlAutoTriggered[j.id] = true;
            triggerBrowserDownload(`/api/admin/downloads/file?id=${encodeURIComponent(j.id)}${j.delete_after ? '&delete=1' : ''}`);
          }
          showToast(`Đã tải xong: ${j.title}`, 'success');
        }
      });
      if (shouldRefreshMusic && state.musicLoaded) loadMusicLibrary(state.musicQuery);
      if (shouldRefreshVideo && state.videoLoaded) loadVideoLibrary(state.videoQuery);

      renderDownloadJobs();
      const hasActive = jobs.some((j) => j.status === 'queued' || j.status === 'downloading' || j.status === 'merging');
      if (hasActive) startDownloadPolling();
      else stopDownloadPolling();
    } catch (err) {
      if (!silent && err.status !== 401) {
        showToast(`Lỗi tải hàng đợi: ${err.message}`, 'error');
      }
    }
  }

  async function openDownloadModal(item) {
    if (!item || !item.id) return;
    const modal = $('dl-modal');
    const body = $('dl-modal-body');
    const sub = $('dl-modal-subtitle');
    const submitBtn = $('dl-modal-submit');
    state.dlModalInspect = null;
    state.dlModalSelectedQuality = '';
    sub.textContent = item.title || item.id;
    body.innerHTML = '<div class="empty-state"><div class="spinner" style="margin:0 auto;"></div><p class="mt-8">Đang quét chất lượng 1K / 2K / 4K...</p></div>';
    submitBtn.disabled = true;
    modal.classList.remove('hidden');

    try {
      const data = await apiJson('/api/admin/downloads/inspect', {
        method: 'POST',
        body: { url: `https://www.youtube.com/watch?v=${item.id}` },
      });
      state.dlModalInspect = data;
      const fmts = Array.isArray(data.formats) ? data.formats : [];
      const defaultFmt = fmts.find((f) => f.supported && f.quality === '1080p')
        || fmts.find((f) => f.supported && f.quality === '720p')
        || fmts.find((f) => f.supported);
      state.dlModalSelectedQuality = defaultFmt ? defaultFmt.quality : '';

      body.innerHTML = `
        <div class="dl-format-grid">
          ${fmts.map((f) => `
            <button type="button" class="dl-format-btn${f.quality === state.dlModalSelectedQuality ? ' selected' : ''}" data-dl-fmt="${escapeHtml(f.quality)}" ${f.supported ? '' : 'disabled'}>
              <span class="dl-format-label">${escapeHtml(f.label)}</span>
              <span class="dl-format-meta">${f.supported ? (f.est_bytes > 0 ? `≈ ${escapeHtml(formatBytes(f.est_bytes))}` : 'Hỗ trợ') : 'Video không hỗ trợ'}</span>
            </button>
          `).join('')}
        </div>
      `;
      submitBtn.disabled = !state.dlModalSelectedQuality;
    } catch (err) {
      body.innerHTML = `<div class="alert alert--danger">Không thể quét định dạng: ${escapeHtml(err.message)}</div>`;
    }
  }

  function renderDlInspectPanel(data) {
    const box = $('dl-inspect-result');
    if (!box) return;
    if (!data) {
      box.classList.add('hidden');
      box.innerHTML = '';
      return;
    }
    box.classList.remove('hidden');

    if (data.is_playlist) {
      const items = Array.isArray(data.items) ? data.items : [];
      box.innerHTML = `
        <div class="card-header" style="margin-bottom:8px;">
          <div>
            <strong>${escapeHtml(data.playlist_title || 'YouTube Playlist')}</strong>
            <div class="muted small">${items.length} video</div>
          </div>
          <div class="toolbar">
            <button type="button" class="btn btn--secondary btn--sm" id="dl-pl-import-btn">+ Nhập vào tab Playlist</button>
          </div>
        </div>
        <div class="toolbar mt-8">
          <select id="dl-pl-quality" class="select select--sm" style="width:auto">
            <option value="mp3_192">MP3 192 kbps (Kho nhạc)</option>
            <option value="mp3_320">MP3 320 kbps (Kho nhạc)</option>
            <option value="720p">720p HD (MP4)</option>
            <option value="1080p" selected>1080p · 1K Full HD</option>
            <option value="1440p">1440p · 2K QHD</option>
            <option value="2160p">2160p · 4K UHD</option>
          </select>
          <select id="dl-pl-savemode" class="select select--sm" style="width:auto">
            <option value="nas">Lưu vào NAS</option>
            <option value="both">Lưu NAS + Tải về máy local</option>
          </select>
          <button type="button" class="btn btn--primary btn--sm" id="dl-pl-start-btn">Tải mục đã chọn</button>
          <button type="button" class="btn btn--ghost btn--sm" id="dl-pl-toggle-all">Bỏ chọn hết</button>
        </div>
        <div class="dl-pl-checklist">
          ${items.map((it, i) => `
            <label class="dl-pl-row">
              <input type="checkbox" class="dl-pl-check" value="${i}" checked>
              <span class="truncate" style="flex:1">${escapeHtml(it.title || it.id)}</span>
              <span class="muted small mono">${escapeHtml(formatDuration(it.duration))}</span>
            </label>
          `).join('')}
        </div>
      `;
      return;
    }

    const fmts = Array.isArray(data.formats) ? data.formats : [];
    const defaultFmt = fmts.find((f) => f.supported && f.quality === '1080p')
      || fmts.find((f) => f.supported && f.quality === '720p')
      || fmts.find((f) => f.supported);
    const selectedQ = defaultFmt ? defaultFmt.quality : '';
    const thumb = safeUrl(data.thumb, true);
    box.dataset.selectedQuality = selectedQ;
    box.innerHTML = `
      <div class="dl-inspect-head">
        ${thumb ? `<img class="dl-inspect-thumb" src="${escapeHtml(thumb)}" alt="">` : ''}
        <div style="min-width:0;flex:1">
          <div style="font-weight:700">${escapeHtml(data.title || data.url)}</div>
          <div class="muted small">${escapeHtml(data.channel || 'YouTube')} ${data.duration ? '· ' + escapeHtml(formatDuration(data.duration)) : ''}</div>
        </div>
      </div>
      <div class="dl-format-grid">
        ${fmts.map((f) => `
          <button type="button" class="dl-format-btn${f.quality === selectedQ ? ' selected' : ''}" data-inline-fmt="${escapeHtml(f.quality)}" ${f.supported ? '' : 'disabled'}>
            <span class="dl-format-label">${escapeHtml(f.label)}</span>
            <span class="dl-format-meta">${f.supported ? (f.est_bytes > 0 ? `≈ ${escapeHtml(formatBytes(f.est_bytes))}` : 'Hỗ trợ') : 'Video không hỗ trợ'}</span>
          </button>
        `).join('')}
      </div>
      <div class="toolbar mt-12">
        <select id="dl-inline-savemode" class="select select--sm" style="width:auto">
          <option value="nas">Lưu vào NAS</option>
          <option value="both">Lưu NAS + Tự tải về máy local</option>
          <option value="local">Chỉ tải về máy local (xóa bản NAS)</option>
        </select>
        <button type="button" class="btn btn--primary btn--sm" id="dl-inline-start-btn" ${selectedQ ? '' : 'disabled'}>Bắt đầu tải</button>
      </div>
    `;
  }

  function bindMediaHub() {
    document.querySelectorAll('[data-lib-subtab]').forEach((btn) => {
      btn.addEventListener('click', () => switchLibSubTab(btn.dataset.libSubtab));
    });

    $('dl-inspect-form')?.addEventListener('submit', async (e) => {
      e.preventDefault();
      const url = $('dl-url-input').value.trim();
      if (!url) {
        showToast('Vui lòng dán link YouTube video hoặc playlist.', 'warning');
        return;
      }
      const btn = $('dl-inspect-btn');
      setButtonLoading(btn, true, 'Đang phân tích...');
      try {
        const data = await apiJson('/api/admin/downloads/inspect', {
          method: 'POST',
          body: { url },
        });
        state.dlInspectData = data;
        renderDlInspectPanel(data);
      } catch (err) {
        showToast(`Phân tích thất bại: ${err.message}`, 'error');
      } finally {
        setButtonLoading(btn, false);
      }
    });

    $('dl-inspect-result')?.addEventListener('click', async (e) => {
      const box = $('dl-inspect-result');
      const fmtBtn = e.target.closest('[data-inline-fmt]');
      if (fmtBtn && !fmtBtn.disabled) {
        box.dataset.selectedQuality = fmtBtn.dataset.inlineFmt;
        box.querySelectorAll('[data-inline-fmt]').forEach((b) => b.classList.toggle('selected', b === fmtBtn));
        return;
      }
      if (e.target.id === 'dl-inline-start-btn' && state.dlInspectData && !state.dlInspectData.is_playlist) {
        const quality = box.dataset.selectedQuality;
        if (!quality) return;
        const flags = saveModeToFlags($('dl-inline-savemode').value);
        try {
          await apiJson('/api/admin/downloads', {
            method: 'POST',
            body: {
              url: state.dlInspectData.url,
              video_id: state.dlInspectData.id,
              title: state.dlInspectData.title,
              quality,
              ...flags,
            },
          });
          showToast('Đã thêm vào hàng đợi tải xuống!', 'success');
          loadDownloadJobs();
        } catch (err) {
          showToast(`Không thể tạo tác vụ tải: ${err.message}`, 'error');
        }
        return;
      }
      if (e.target.id === 'dl-pl-toggle-all') {
        const checks = Array.from(box.querySelectorAll('.dl-pl-check'));
        const allChecked = checks.every((c) => c.checked);
        checks.forEach((c) => { c.checked = !allChecked; });
        e.target.textContent = allChecked ? 'Chọn tất cả' : 'Bỏ chọn hết';
        return;
      }
      if (e.target.id === 'dl-pl-start-btn' && state.dlInspectData && state.dlInspectData.is_playlist) {
        const quality = $('dl-pl-quality').value;
        const flags = saveModeToFlags($('dl-pl-savemode').value);
        const selected = Array.from(box.querySelectorAll('.dl-pl-check:checked'))
          .map((c) => state.dlInspectData.items[Number(c.value)])
          .filter(Boolean)
          .map((it) => ({
            url: `https://www.youtube.com/watch?v=${it.id}`,
            video_id: it.id,
            title: it.title || it.id,
          }));
        if (selected.length === 0) {
          showToast('Hãy chọn ít nhất 1 video.', 'warning');
          return;
        }
        try {
          await apiJson('/api/admin/downloads', {
            method: 'POST',
            body: { items: selected, quality, ...flags },
          });
          showToast(`Đã thêm ${selected.length} mục vào hàng đợi tải!`, 'success');
          loadDownloadJobs();
        } catch (err) {
          showToast(`Tải playlist thất bại: ${err.message}`, 'error');
        }
        return;
      }
      if (e.target.id === 'dl-pl-import-btn' && state.dlInspectData && state.dlInspectData.is_playlist) {
        const q = $('dl-pl-quality')?.value || 'mp3_192';
        const kind = q.startsWith('mp3_') ? 'audio' : 'video';
        try {
          await apiJson('/api/admin/playlists/import', {
            method: 'POST',
            body: { url: state.dlInspectData.playlist_url, name: state.dlInspectData.playlist_title, kind },
          });
          showToast('Đã nhập Playlist YouTube thành công!', 'success');
          state.playlistsLoaded = false;
        } catch (err) {
          showToast(`Nhập Playlist thất bại: ${err.message}`, 'error');
        }
      }
    });

    $('dl-refresh-btn')?.addEventListener('click', () => loadDownloadJobs());
    $('dl-clear-done-btn')?.addEventListener('click', async () => {
      try {
        await apiJson('/api/admin/downloads', { method: 'DELETE' });
        loadDownloadJobs();
      } catch (err) {
        showToast(`Lỗi dọn hàng đợi: ${err.message}`, 'error');
      }
    });

    $('dl-jobs-list')?.addEventListener('click', async (e) => {
      const cancelBtn = e.target.closest('[data-dl-cancel]');
      if (cancelBtn) {
        try {
          await apiJson('/api/admin/downloads/cancel', { method: 'POST', body: { id: cancelBtn.dataset.dlCancel } });
          loadDownloadJobs();
        } catch (err) {
          showToast(`Hủy tải lỗi: ${err.message}`, 'error');
        }
        return;
      }
      const playBtn = e.target.closest('[data-dl-play]');
      if (playBtn) {
        const job = (state.dlJobs || []).find((j) => j.id === playBtn.dataset.dlPlay);
        if (job && job.file_rel) {
          playTrack({
            type: job.target === 'music' ? 'library_audio' : 'library_video',
            mode: job.target === 'music' ? 'audio' : 'video',
            id: job.file_rel,
            title: job.title || job.file_name,
            channel: job.target === 'music' ? 'Nhạc offline' : 'Video offline',
          });
        }
      }
    });

    // Video library events
    $('vid-search-form')?.addEventListener('submit', (e) => {
      e.preventDefault();
      loadVideoLibrary($('vid-search-input').value);
    });
    $('vid-refresh-btn')?.addEventListener('click', () => loadVideoLibrary($('vid-search-input').value));
    $('vid-play-all-btn')?.addEventListener('click', () => {
      if (state.videoItems.length === 0) {
        showToast('Chưa có video offline nào.', 'warning');
        return;
      }
      setPlayQueue(state.videoItems.map((it) => ({
        type: 'library_video',
        mode: 'video',
        id: it.id,
        title: it.title || it.id,
        channel: 'Video offline',
      })), 0);
    });
    $('vid-table-body')?.addEventListener('click', async (e) => {
      const btn = e.target.closest('[data-vid-action]');
      if (!btn) return;
      const row = btn.closest('tr[data-video-index]');
      if (!row) return;
      const idx = Number(row.dataset.videoIndex);
      const item = state.videoItems[idx];
      if (!item) return;
      const action = btn.dataset.vidAction;
      if (action === 'play') {
        setPlayQueue(state.videoItems.map((it) => ({
          type: 'library_video',
          mode: 'video',
          id: it.id,
          title: it.title || it.id,
          channel: 'Video offline',
        })), idx);
      } else if (action === 'playlist') {
        openAddToPlaylistModal({
          type: 'library_video',
          mode: 'video',
          id: item.id,
          title: item.title || item.id,
          channel: 'Video offline',
        });
      } else if (action === 'rename') {
        openRenameModal(item.id, item.title || item.id, 'video');
      } else if (action === 'delete') {
        const ok = await confirmDialog({
          title: 'Xóa video offline',
          message: `Bạn có chắc muốn xóa "${item.title || item.id}" khỏi NAS?`,
          okText: 'Xóa video',
          okClass: 'btn--danger',
        });
        if (!ok) return;
        try {
          await apiJson(`/api/admin/videos?id=${encodeURIComponent(item.id)}`, { method: 'DELETE' });
          showToast('Đã xóa video.', 'success');
          loadVideoLibrary(state.videoQuery);
          loadDashboard({ silent: true });
        } catch (err) {
          showToast(`Xóa thất bại: ${err.message}`, 'error');
        }
      }
    });

    // Download modal events
    const closeDlModal = () => $('dl-modal')?.classList.add('hidden');
    $('dl-modal-close')?.addEventListener('click', closeDlModal);
    $('dl-modal-cancel')?.addEventListener('click', closeDlModal);
    $('dl-modal-body')?.addEventListener('click', (e) => {
      const btn = e.target.closest('[data-dl-fmt]');
      if (!btn || btn.disabled) return;
      state.dlModalSelectedQuality = btn.dataset.dlFmt;
      $('dl-modal-body').querySelectorAll('[data-dl-fmt]').forEach((b) => b.classList.toggle('selected', b === btn));
      $('dl-modal-submit').disabled = false;
    });
    $('dl-modal-submit')?.addEventListener('click', async () => {
      if (!state.dlModalInspect || !state.dlModalSelectedQuality) return;
      const flags = saveModeToFlags($('dl-modal-savemode').value);
      const submitBtn = $('dl-modal-submit');
      setButtonLoading(submitBtn, true, 'Đang gửi...');
      try {
        await apiJson('/api/admin/downloads', {
          method: 'POST',
          body: {
            url: state.dlModalInspect.url,
            video_id: state.dlModalInspect.id,
            title: state.dlModalInspect.title,
            quality: state.dlModalSelectedQuality,
            ...flags,
          },
        });
        closeDlModal();
        showToast('Đã thêm vào hàng đợi tải! Xem tiến độ ở Kho Media → Kho Video.', 'success');
        loadDownloadJobs(true);
      } catch (err) {
        showToast(`Lỗi tải xuống: ${err.message}`, 'error');
      } finally {
        setButtonLoading(submitBtn, false);
      }
    });
  }

  /* -------------------------------------------------------------------------- */
  /* Playlists (MP3 + Video)                                                    */
  /* -------------------------------------------------------------------------- */

  async function loadPlaylists() {
    try {
      const data = await apiJson('/api/admin/playlists');
      state.playlistsLoaded = true;
      state.playlists = Array.isArray(data && data.playlists) ? data.playlists : [];
      if (state.activePlaylistId && !state.playlists.some((p) => p.id === state.activePlaylistId)) {
        state.activePlaylistId = state.playlists[0] ? state.playlists[0].id : '';
      } else if (!state.activePlaylistId && state.playlists.length > 0) {
        state.activePlaylistId = state.playlists[0].id;
      }
      renderPlaylists();
    } catch (err) {
      if (err.status !== 401) {
        showToast(`Không thể tải playlist: ${err.message}`, 'error');
      }
    }
  }

  function renderPlaylists() {
    const side = $('pl-sidebar-list');
    const titleEl = $('pl-detail-title');
    const metaEl = $('pl-detail-meta');
    const actionsEl = $('pl-detail-actions');
    const tracksEl = $('pl-tracks-list');
    if (!side || !tracksEl) return;

    if (state.playlists.length === 0) {
      side.innerHTML = '<div class="empty-state"><p>Chưa có playlist nào.</p></div>';
      titleEl.textContent = 'Chọn một playlist';
      metaEl.textContent = 'Tạo mới hoặc nhập từ link YouTube Playlist ở trên.';
      actionsEl.classList.add('hidden');
      tracksEl.innerHTML = '<div class="empty-state"><p>Chưa có nội dung.</p></div>';
      return;
    }

    side.innerHTML = state.playlists.map((pl) => `
      <button type="button" class="pl-nav-item${pl.id === state.activePlaylistId ? ' active' : ''}" data-pl-select="${escapeHtml(pl.id)}">
        <span class="pl-nav-title">${escapeHtml(pl.name)}</span>
        <span class="badge badge--neutral">${(pl.tracks || []).length}</span>
      </button>
    `).join('');

    const active = state.playlists.find((p) => p.id === state.activePlaylistId) || state.playlists[0];
    if (!active) return;
    titleEl.textContent = active.name;
    const kindLabel = active.kind === 'audio' ? 'Nhạc MP3' : (active.kind === 'video' ? 'Video' : 'Hỗn hợp');
    metaEl.textContent = `${kindLabel} · ${(active.tracks || []).length} mục`;
    actionsEl.classList.remove('hidden');

    const tracks = active.tracks || [];
    if (tracks.length === 0) {
      tracksEl.innerHTML = '<div class="empty-state"><p>Playlist này chưa có bài nào. Bấm "+ PL" từ YouTube hoặc Kho Media để thêm.</p></div>';
      return;
    }
    tracksEl.innerHTML = tracks.map((tr, i) => {
      const tLabel = tr.type === 'library_audio' ? 'MP3' : (tr.type === 'library_video' ? 'Video NAS' : (tr.mode === 'audio' ? 'YT Audio' : 'YT Video'));
      return `
        <div class="pl-track-row" data-tr-idx="${i}">
          <div class="pl-track-info" data-tr-play="${i}">
            <div class="pl-track-title">${i + 1}. ${escapeHtml(tr.title || tr.id)}</div>
            <div class="pl-track-sub">${escapeHtml(tLabel)}${tr.channel ? ' · ' + escapeHtml(tr.channel) : ''}${tr.duration ? ' · ' + escapeHtml(formatDuration(tr.duration)) : ''}</div>
          </div>
          <div class="toolbar">
            <button type="button" class="btn btn--ghost btn--sm" data-tr-up="${i}" ${i === 0 ? 'disabled' : ''}>↑</button>
            <button type="button" class="btn btn--ghost btn--sm" data-tr-down="${i}" ${i === tracks.length - 1 ? 'disabled' : ''}>↓</button>
            <button type="button" class="btn btn--danger-soft btn--sm" data-tr-del="${escapeHtml(tr.uid)}">✕</button>
          </div>
        </div>
      `;
    }).join('');
  }

  async function openAddToPlaylistModal(track) {
    state.plAddPendingTrack = track;
    $('pl-add-modal-track').textContent = track.title || track.id;
    $('pl-add-new-name').value = '';
    $('pl-add-modal').classList.remove('hidden');
    if (!state.playlistsLoaded) {
      await loadPlaylists();
    }
    const list = $('pl-add-list');
    if (state.playlists.length === 0) {
      list.innerHTML = '<p class="muted small">Chưa có playlist nào. Hãy tạo mới bên dưới.</p>';
    } else {
      list.innerHTML = state.playlists.map((pl) => `
        <button type="button" class="pl-pick-btn" data-pick-pl="${escapeHtml(pl.id)}">
          <span>${escapeHtml(pl.name)}</span>
          <span class="badge badge--neutral">${(pl.tracks || []).length}</span>
        </button>
      `).join('');
    }
  }

  function bindPlaylists() {
    const closeAddModal = () => {
      $('pl-add-modal')?.classList.add('hidden');
      state.plAddPendingTrack = null;
    };
    $('pl-add-modal-close')?.addEventListener('click', closeAddModal);
    $('pl-add-queue-btn')?.addEventListener('click', () => {
      if (state.plAddPendingTrack) addToPlayQueue(state.plAddPendingTrack);
      closeAddModal();
    });
    $('pl-add-list')?.addEventListener('click', async (e) => {
      const btn = e.target.closest('[data-pick-pl]');
      if (!btn || !state.plAddPendingTrack) return;
      try {
        await apiJson('/api/admin/playlists/tracks', {
          method: 'POST',
          body: { id: btn.dataset.pickPl, tracks: [state.plAddPendingTrack] },
        });
        showToast('Đã thêm vào Playlist!', 'success');
        closeAddModal();
        loadPlaylists();
      } catch (err) {
        showToast(`Lỗi thêm vào Playlist: ${err.message}`, 'error');
      }
    });
    $('pl-add-new-form')?.addEventListener('submit', async (e) => {
      e.preventDefault();
      const name = $('pl-add-new-name').value.trim();
      if (!name || !state.plAddPendingTrack) return;
      try {
        await apiJson('/api/admin/playlists', {
          method: 'POST',
          body: { name, kind: state.plAddPendingTrack.mode === 'video' ? 'video' : 'mixed', tracks: [state.plAddPendingTrack] },
        });
        showToast(`Đã tạo playlist "${name}" và thêm bài!`, 'success');
        closeAddModal();
        loadPlaylists();
      } catch (err) {
        showToast(`Tạo playlist lỗi: ${err.message}`, 'error');
      }
    });

    $('pl-create-btn')?.addEventListener('click', async () => {
      const name = window.prompt('Nhập tên Playlist mới:');
      if (!name || !name.trim()) return;
      try {
        const res = await apiJson('/api/admin/playlists', {
          method: 'POST',
          body: { name: name.trim(), kind: 'mixed', tracks: [] },
        });
        if (res.playlist && res.playlist.id) state.activePlaylistId = res.playlist.id;
        showToast('Đã tạo Playlist mới!', 'success');
        loadPlaylists();
      } catch (err) {
        showToast(`Tạo playlist lỗi: ${err.message}`, 'error');
      }
    });

    $('pl-import-form')?.addEventListener('submit', async (e) => {
      e.preventDefault();
      const url = $('pl-import-url').value.trim();
      const kind = $('pl-import-kind').value;
      if (!url) return;
      const btn = $('pl-import-btn');
      setButtonLoading(btn, true, 'Đang nhập...');
      try {
        const res = await apiJson('/api/admin/playlists/import', {
          method: 'POST',
          body: { url, kind },
        });
        $('pl-import-url').value = '';
        if (res.playlist && res.playlist.id) state.activePlaylistId = res.playlist.id;
        showToast(`Đã nhập ${res.imported || 0} mục từ YouTube!`, 'success');
        loadPlaylists();
      } catch (err) {
        showToast(`Nhập Playlist lỗi: ${err.message}`, 'error');
      } finally {
        setButtonLoading(btn, false);
      }
    });

    $('pl-sidebar-list')?.addEventListener('click', (e) => {
      const btn = e.target.closest('[data-pl-select]');
      if (!btn) return;
      state.activePlaylistId = btn.dataset.plSelect;
      renderPlaylists();
    });

    $('pl-play-all-btn')?.addEventListener('click', () => {
      const pl = state.playlists.find((p) => p.id === state.activePlaylistId);
      if (!pl || !pl.tracks || pl.tracks.length === 0) return;
      state.shuffle = false;
      setPlayQueue(pl.tracks, 0);
    });
    $('pl-shuffle-btn')?.addEventListener('click', () => {
      const pl = state.playlists.find((p) => p.id === state.activePlaylistId);
      if (!pl || !pl.tracks || pl.tracks.length === 0) return;
      state.shuffle = true;
      setPlayQueue(pl.tracks, Math.floor(Math.random() * pl.tracks.length));
    });
    $('pl-rename-btn')?.addEventListener('click', async () => {
      const pl = state.playlists.find((p) => p.id === state.activePlaylistId);
      if (!pl) return;
      const name = window.prompt('Tên Playlist mới:', pl.name);
      if (!name || !name.trim()) return;
      try {
        await apiJson('/api/admin/playlists/update', { method: 'POST', body: { id: pl.id, name: name.trim() } });
        loadPlaylists();
      } catch (err) {
        showToast(`Đổi tên lỗi: ${err.message}`, 'error');
      }
    });
    $('pl-delete-btn')?.addEventListener('click', async () => {
      const pl = state.playlists.find((p) => p.id === state.activePlaylistId);
      if (!pl) return;
      const ok = await confirmDialog({
        title: 'Xóa Playlist',
        message: `Bạn có chắc muốn xóa playlist "${pl.name}"?`,
        okText: 'Xóa',
        okClass: 'btn--danger',
      });
      if (!ok) return;
      try {
        await apiJson(`/api/admin/playlists?id=${encodeURIComponent(pl.id)}`, { method: 'DELETE' });
        state.activePlaylistId = '';
        loadPlaylists();
      } catch (err) {
        showToast(`Xóa lỗi: ${err.message}`, 'error');
      }
    });

    $('pl-tracks-list')?.addEventListener('click', async (e) => {
      const pl = state.playlists.find((p) => p.id === state.activePlaylistId);
      if (!pl) return;
      const playEl = e.target.closest('[data-tr-play]');
      if (playEl) {
        setPlayQueue(pl.tracks || [], Number(playEl.dataset.trPlay) || 0);
        return;
      }
      const delBtn = e.target.closest('[data-tr-del]');
      if (delBtn) {
        try {
          await apiJson(`/api/admin/playlists/tracks?id=${encodeURIComponent(pl.id)}&uid=${encodeURIComponent(delBtn.dataset.trDel)}`, { method: 'DELETE' });
          loadPlaylists();
        } catch (err) {
          showToast(`Xóa mục lỗi: ${err.message}`, 'error');
        }
        return;
      }
      const upBtn = e.target.closest('[data-tr-up]');
      const downBtn = e.target.closest('[data-tr-down]');
      if (upBtn || downBtn) {
        const idx = Number((upBtn || downBtn).dataset[upBtn ? 'trUp' : 'trDown']);
        const swap = upBtn ? idx - 1 : idx + 1;
        const tracks = [...(pl.tracks || [])];
        if (swap < 0 || swap >= tracks.length) return;
        [tracks[idx], tracks[swap]] = [tracks[swap], tracks[idx]];
        try {
          await apiJson('/api/admin/playlists/update', {
            method: 'POST',
            body: { id: pl.id, tracks, replace_tracks: true },
          });
          loadPlaylists();
        } catch (err) {
          showToast(`Sắp xếp lỗi: ${err.message}`, 'error');
        }
      }
    });
  }

  /* -------------------------------------------------------------------------- */
  /* Bootstrap                                                                  */
  /* -------------------------------------------------------------------------- */

  document.addEventListener('DOMContentLoaded', () => {
    bindModals();
    bindAuth();
    bindNavigation();
    bindOverview();
    bindDevices();
    bindYouTube();
    bindLibrary();
    bindMediaHub();
    bindPlaylists();
    bindCookies();
    bindUpdates();
    bindSettings();
    initAuth();
  });
})();
