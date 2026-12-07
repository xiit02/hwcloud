(() => {
  'use strict';

  const $ = (id) => document.getElementById(id);

  const state = {
    view: 'overview',
    needSetup: false,
    selectedAccount: '',
    overview: null,
    scheduler: null,
    logFilter: 'all',
    logSearch: '',
    logAutoScroll: true,
    selectedPushChannel: 'feishu',
    pushChannelAutoPicked: false,
    nextKeepaliveAtMs: 0,
    pollTimer: null,
    tickTimer: null,
    pollMs: 8000,
    overviewInFlight: false,
    sigs: {
      selector: '',
      overviewPipeline: '',
      fullPipeline: '',
      trend: '',
      miniLogs: '',
      accounts: '',
      fullLogs: '',
    },
  };

  function esc(s) {
    return String(s == null ? '' : s)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  function toast(msg, kind = 'info') {
    const el = document.createElement('div');
    el.className = 'toast ' + (kind === 'ok' ? 'ok' : kind === 'err' ? 'err' : '');
    el.textContent = msg;
    $('toastStack').appendChild(el);
    setTimeout(() => el.remove(), 3800);
  }

  async function api(url, opts = {}) {
    const controller = new AbortController();
    const timeout = setTimeout(() => controller.abort(), opts.timeoutMs || 25000);
    try {
      const resp = await fetch(url, {
        credentials: 'same-origin',
        headers: opts.body ? { 'Content-Type': 'application/json', ...(opts.headers || {}) } : (opts.headers || {}),
        method: opts.method || 'GET',
        body: opts.body,
        signal: controller.signal,
      });
      const text = await resp.text();
      let data = {};
      try { data = text ? JSON.parse(text) : {}; } catch { data = { raw: text }; }

      if (resp.status === 401 || (data && data.need_login)) {
        showAuthGate(false, (data && data.error) || '登录已过期，请重新登录');
        throw new Error('need_login');
      }
      if (!resp.ok && data && data.error) {
        throw new Error(data.error);
      }
      return data;
    } catch (err) {
      if (err && (err.name === 'AbortError' || /signal is aborted/i.test(String(err.message || '')))) {
        throw new Error('请求超时，后台操作可能仍在执行，请查看「运行日志」或稍后重试');
      }
      throw err;
    } finally {
      clearTimeout(timeout);
    }
  }

  // ===== Auth Flow =====
  function showAuthGate(needSetup, errText = '') {
    state.needSetup = !!needSetup;
    $('appShell').classList.add('hidden');
    $('authGate').classList.remove('hidden');
    if (needSetup) {
      $('authSubtitle').textContent = '首次使用 · 创建本地控制台管理员账号';
      $('authSubmitBtn').textContent = '创建管理员并进入控制台';
    } else {
      $('authSubtitle').textContent = '请输入管理员账号与密码登录控制台';
      $('authSubmitBtn').textContent = '登录控制台';
    }
    if (errText) {
      $('authError').textContent = errText;
      $('authError').classList.remove('hidden');
    } else {
      $('authError').classList.add('hidden');
    }
  }

  function showAppShell(username) {
    $('authGate').classList.add('hidden');
    $('appShell').classList.remove('hidden');
    $('currentAdminName').textContent = username || 'admin';
  }

  async function initAuth() {
    try {
      const st = await api('/api/auth/state');
      if (st.broken) {
        showAuthGate(false, st.error || '账户文件损坏');
        return;
      }
      if (st.need_setup) {
        showAuthGate(true);
        return;
      }
      if (!st.logged_in) {
        showAuthGate(false);
        return;
      }
      showAppShell(st.username);
      await startDashboard();
    } catch (e) {
      showAuthGate(false, '无法连接本地服务：' + e.message);
    }
  }

  $('authForm').addEventListener('submit', async (ev) => {
    ev.preventDefault();
    $('authError').classList.add('hidden');
    const username = $('authUsername').value.trim();
    const password = $('authPassword').value;
    const ep = state.needSetup ? '/api/auth/setup' : '/api/auth/login';
    try {
      const res = await api(ep, {
        method: 'POST',
        body: JSON.stringify({ username, password }),
      });
      if (res.error) {
        $('authError').textContent = res.error;
        $('authError').classList.remove('hidden');
        return;
      }
      showAppShell(res.username || username);
      await startDashboard();
    } catch (e) {
      $('authError').textContent = e.message;
      $('authError').classList.remove('hidden');
    }
  });

  $('logoutBtn').addEventListener('click', async () => {
    await api('/api/auth/logout', { method: 'POST' }).catch(() => {});
    stopLoops();
    showAuthGate(false);
  });

  // ===== Navigation =====
  const VIEW_TITLES = {
    overview: '总览仪表盘',
    accounts: '账号与会话',
    pipeline: '任务流水线',
    scheduler: '定时巡航',
    push: '通知推送',
    logs: '实时运行日志',
  };
  const VIEW_SUBTITLES = {
    overview: '24 小时无人值守 · 云电脑常驻巡航',
    accounts: '多账号 Chrome 持久化 Profile 隔离与 SSO 会话管理',
    pipeline: '日常、周常与月度展览馆任务进度及单步重跑调试',
    scheduler: '专为云电脑挂机设计 · 统一串行巡航，自动防重与补漏',
    push: '飞书 · 邮箱 SMTP · 钉钉 · 企业微信 · Telegram · Bark · PushPlus 多通道独立告警配置',
    logs: '结构化运行终端 · 按任务阶段与通道快速筛选排查',
  };

  function setTextIfChanged(el, txt) {
    if (el && el.textContent !== txt) el.textContent = txt;
  }

  function switchView(view) {
    state.view = view;
    setTextIfChanged($('viewTitle'), VIEW_TITLES[view] || '总览仪表盘');
    setTextIfChanged($('viewSubtitle'), VIEW_SUBTITLES[view] || '');
    document.querySelectorAll('.nav-item').forEach((btn) => {
      btn.classList.toggle('active', btn.dataset.view === view);
    });
    document.querySelectorAll('.view').forEach((sec) => {
      sec.classList.toggle('active', sec.id === 'view-' + view);
    });
    if ($('topbarActions')) {
      $('topbarActions').classList.toggle('hidden', view !== 'overview' && view !== 'pipeline');
    }
    if (state.overview) renderOverview(state.overview);
    if (view === 'scheduler') loadScheduler();
    if (view === 'push') loadPushConfig();
    if (view === 'logs') loadFullLogs();
  }

  document.querySelectorAll('.nav-item').forEach((btn) => {
    btn.addEventListener('click', () => switchView(btn.dataset.view));
  });
  document.querySelectorAll('[data-nav]').forEach((btn) => {
    btn.addEventListener('click', () => switchView(btn.dataset.nav));
  });

  // ===== Modal Helpers =====
  function openModal(title, html) {
    $('modalTitle').textContent = title;
    $('modalBody').innerHTML = html;
    $('modalBackdrop').classList.remove('hidden');
  }
  function closeModal() {
    $('modalBackdrop').classList.add('hidden');
    $('modalBody').innerHTML = '';
  }
  $('modalCloseBtn').addEventListener('click', closeModal);
  $('modalBackdrop').addEventListener('click', (e) => {
    if (e.target === $('modalBackdrop')) closeModal();
  });

  // ===== Dashboard Refresh =====
  function scheduleNextPoll() {
    if (state.pollTimer) clearTimeout(state.pollTimer);
    if (!state.tickTimer) return;
    state.pollTimer = setTimeout(async () => {
      if (!document.hidden) {
        await refreshOverview();
      }
      scheduleNextPoll();
    }, state.pollMs);
  }

  document.addEventListener('visibilitychange', () => {
    if (!document.hidden && state.tickTimer) {
      updateCountdown();
      refreshOverview();
    }
  });

  async function startDashboard() {
    stopLoops();
    if ($('topbarActions')) {
      $('topbarActions').classList.toggle('hidden', state.view !== 'overview' && state.view !== 'pipeline');
    }
    await refreshOverview();
    await loadPushConfig();
    state.tickTimer = setInterval(updateCountdown, 1000);
    scheduleNextPoll();
  }

  function stopLoops() {
    if (state.pollTimer) clearTimeout(state.pollTimer);
    if (state.tickTimer) clearInterval(state.tickTimer);
    state.pollTimer = null;
    state.tickTimer = null;
  }

  function updateCountdown() {
    if (document.hidden) return;
    if (!state.nextKeepaliveAtMs) {
      setTextIfChanged($('keepaliveCountdown'), '--:--');
      setTextIfChanged($('schedKeepaliveBadge'), '运行中');
      return;
    }
    const sec = Math.max(0, Math.floor((state.nextKeepaliveAtMs - Date.now()) / 1000));
    const mm = String(Math.floor(sec / 60)).padStart(2, '0');
    const ss = String(sec % 60).padStart(2, '0');
    const str = `${mm}:${ss}`;
    setTextIfChanged($('keepaliveCountdown'), str);
    setTextIfChanged($('schedKeepaliveBadge'), sec > 0 ? `运行中 · 下次 ${str}` : '正在巡检…');
  }

  async function refreshOverview() {
    if (state.overviewInFlight) return;
    state.overviewInFlight = true;
    try {
      const q = state.selectedAccount ? `?id=${encodeURIComponent(state.selectedAccount)}` : '';
      const ov = await api('/api/overview' + q);
      state.overview = ov;
      if (!state.selectedAccount && ov.selected_account) {
        state.selectedAccount = ov.selected_account;
      }
      if (ov.app && ov.app.next_keepalive_sec > 0) {
        state.nextKeepaliveAtMs = Date.now() + ov.app.next_keepalive_sec * 1000;
      }
      renderOverview(ov);
    } catch (e) {
      if (e.message !== 'need_login') console.warn('overview err:', e);
    } finally {
      state.overviewInFlight = false;
    }
  }

  function syncKeepaliveSegUI(kaMin) {
    document.querySelectorAll('#kaIntervalSeg .seg-btn').forEach((btn) => {
      btn.classList.toggle('active', parseInt(btn.dataset.kaMin, 10) === kaMin);
    });
  }

  function renderPeriodicSummaries(ov) {
    const p = ov.periodic || {};
    const steps = ov.pipeline || [];
    const dTotal = p.daily_total || 5;
    const dDone = p.ready ? (p.daily_done || 0) : steps.filter((s) => s.key !== 'blog' && s.done).length;
    const wTotal = p.weekly_total || 4;
    const wDone = p.weekly_done || 0;
    const mTotal = p.monthly_total || 1;
    const mDone = p.monthly_done || 0;

    // Overview KPI 3
    setTextIfChanged($('kpiGrowBadge'), `${dDone} / ${dTotal}`);
    const pct = dTotal > 0 ? Math.min(100, Math.round((dDone / dTotal) * 100)) : 0;
    if ($('kpiDailyProgressBar')) $('kpiDailyProgressBar').style.width = pct + '%';
    const tagEl = $('kpiGrowStateTag');
    if (tagEl) {
      const doneAll = dDone >= dTotal;
      setTextIfChanged(tagEl, doneAll ? '全部完成' : (dDone > 0 ? '进行中' : '待执行'));
      const cls = 'badge ' + (doneAll ? 'badge-emerald' : (dDone > 0 ? 'badge-cyan' : 'badge-muted'));
      if (tagEl.className !== cls) tagEl.className = cls;
    }
    setTextIfChanged($('kpiGrowSub'), p.ready ? `周常 ${wDone}/${wTotal} · 月度 ${mDone}/${mTotal}` : '等待成长中心进度同步…');

    // Pipeline View summary cards
    setTextIfChanged($('pipeDailyCount'), `${dDone} / ${dTotal}`);
    if ($('pipeDailyBar')) $('pipeDailyBar').style.width = pct + '%';
    setTextIfChanged($('pipeWeeklyCount'), p.ready ? `${wDone} / ${wTotal}` : `-- / ${wTotal}`);
    if ($('pipeWeeklyBar')) $('pipeWeeklyBar').style.width = (p.ready && wTotal > 0 ? Math.min(100, Math.round((wDone / wTotal) * 100)) : 0) + '%';
    setTextIfChanged($('pipeMonthlyCount'), p.ready ? `${mDone} / ${mTotal}` : `-- / ${mTotal}`);
    if ($('pipeMonthlyBar')) $('pipeMonthlyBar').style.width = (p.ready && mTotal > 0 ? Math.min(100, Math.round((mDone / mTotal) * 100)) : 0) + '%';
  }

  function renderLogsAccountStrip(accounts) {
    const el = $('logsAccountStrip');
    if (!el) return;
    const sig = JSON.stringify(accounts.map((a) => [a.id, a.remark, a.alive, a.beans, a.gitcode_bind_state, a.auto_keep_alive]));
    if (state.sigs.logsAcc === sig) return;
    state.sigs.logsAcc = sig;
    const pills = accounts.map((a) => {
      const sso = a.sso || {};
      const statusHtml = a.alive
        ? (sso.sso_alive ? '<span class="badge badge-emerald">● SSO 在线</span>' : '<span class="badge badge-amber">● 成长在线</span>')
        : '<span class="badge badge-red">● 离线</span>';
      const gcHtml = a.gitcode_bind_state === 'bound'
        ? '<span class="badge badge-cyan">GitCode 已绑定</span>'
        : (a.gitcode_user ? '<span class="badge badge-amber">GitCode 待核验</span>' : '');
      return `
        <div class="log-acc-pill">
          <span class="log-acc-name">${esc(a.remark || a.username || a.id)}</span>
          ${statusHtml}
          <span class="log-acc-meta">积分 <strong>${a.beans >= 0 ? a.beans.toLocaleString() : '—'}</strong></span>
          ${gcHtml}
          <span class="log-acc-meta">自动保活：${a.auto_keep_alive ? '开' : '关'}</span>
        </div>
      `;
    }).join('');
    el.innerHTML = pills + '<button type="button" class="log-acc-add" id="btnLogsQuickAdd">+ 添加账号</button>';
    const addBtn = $('btnLogsQuickAdd');
    if (addBtn) addBtn.onclick = () => $('btnOpenAddAccount').click();
  }

  function renderOverview(ov) {
    const app = ov.app || {};
    setTextIfChanged($('sysMemory'), `${app.memory_mb || '--'} MB`);
    setTextIfChanged($('trayStatusText'), app.tray_mode ? '托盘后台常驻中' : '后台服务运行中');
    setTextIfChanged($('brandModeText'), app.tray_mode ? '托盘运行中' : '服务运行中');
    if ($('autostartToggle').checked !== !!app.autostart) {
      $('autostartToggle').checked = !!app.autostart;
    }
    const kaMin = app.keepalive_interval_min || 15;
    setTextIfChanged($('keepaliveSchedulePill'), `每 ${kaMin} 分钟保活`);
    syncKeepaliveSegUI(kaMin);

    // Account Selector (skip rebuild if unchanged or actively focused)
    const accounts = ov.accounts || [];
    const sel = $('accountSelector');
    const prevVal = state.selectedAccount;
    const selectorSig = accounts.map((a) => `${a.id}|${a.remark || ''}|${a.username || ''}`).join('\n');
    if (state.sigs.selector !== selectorSig && document.activeElement !== sel) {
      state.sigs.selector = selectorSig;
      sel.innerHTML = accounts.length
        ? accounts.map((a) => {
            const title = a.remark ? `${a.remark} (${a.username || a.id})` : (a.username ? `${a.username} (${a.id})` : a.id);
            return `<option value="${esc(a.id)}">${esc(title)}</option>`;
          }).join('')
        : '<option value="">暂无账号</option>';
    }
    if (prevVal && accounts.some((a) => a.id === prevVal) && sel.value !== prevVal) {
      sel.value = prevVal;
    }
    const activeAcc = accounts.find((a) => a.id === (sel.value || prevVal)) || accounts[0];

    // Active job banner & adaptive poll interval
    const runningJob = (ov.jobs || []).find((j) => j.running);
    state.pollMs = runningJob ? 2500 : 8000;
    if (runningJob) {
      $('activeJobBanner').classList.remove('hidden');
      setTextIfChanged($('activeJobTitle'), `${runningJob.label || runningJob.name}（${runningJob.account}）`);
      setTextIfChanged($('activeJobStep'), runningJob.step || '正在运行…');
      const elSec = Math.max(0, Math.floor((Date.now() - new Date(runningJob.started).getTime()) / 1000));
      setTextIfChanged($('activeJobElapsed'), elSec + 's');
    } else {
      $('activeJobBanner').classList.add('hidden');
    }

    if (state.view === 'overview') {
      // KPI 1: Points
      setTextIfChanged($('kpiTotalPoints'), ov.total_points >= 0 ? ov.total_points.toLocaleString() : '—');
      const d = ov.today_delta || 0;
      const dBadge = $('kpiTodayDelta');
      setTextIfChanged(dBadge, d >= 0 ? `今日 +${d}` : `今日 ${d}`);
      const dCls = 'badge ' + (d > 0 ? 'badge-emerald' : 'badge-cyan');
      if (dBadge.className !== dCls) dBadge.className = dCls;

      // KPI 2: SSO Keepalive
      if (activeAcc) {
        const sso = activeAcc.sso || {};
        const ssoBadge = $('kpiSsoBadge');
        let ssoTxt, ssoCls;
        if (sso.sso_alive) {
          ssoTxt = `● 在线 (auth=${sso.auth_code || 201})`;
          ssoCls = 'badge-lg badge-emerald';
        } else if (activeAcc.alive) {
          ssoTxt = '● 成长在线 · SSO待续';
          ssoCls = 'badge-lg badge-amber';
        } else {
          ssoTxt = '● 已离线 · 需重登';
          ssoCls = 'badge-lg badge-red';
        }
        setTextIfChanged(ssoBadge, ssoTxt);
        if (ssoBadge.className !== ssoCls) ssoBadge.className = ssoCls;
        setTextIfChanged($('kpiSsoSub'), sso.updated_at ? `最近触活 ${sso.updated_at} · 每 ${kaMin} 分钟` : `每 ${kaMin} 分钟自动巡检`);

        const nameLabel = activeAcc.username ? `${activeAcc.id} · ${activeAcc.username}` : activeAcc.id;
        setTextIfChanged($('overviewAccountDesc'), `当前账号：${nameLabel}`);
      } else {
        setTextIfChanged($('kpiSsoBadge'), '暂无账号');
        if ($('kpiSsoBadge').className !== 'badge-lg badge-muted') $('kpiSsoBadge').className = 'badge-lg badge-muted';
        setTextIfChanged($('kpiSsoSub'), '添加账号后自动启用保活');
        setTextIfChanged($('overviewAccountDesc'), '暂无账号，点击右侧「Chrome 登录」直接扫码/账密入库');
      }

      // KPI 3: Daily & Periodic progress
      renderPeriodicSummaries(ov);

      // KPI 4: Multi-Channel Push
      const push = ov.push || {};
      const pushBadge = $('kpiPushBadge');
      const activeChs = Array.isArray(push.active_channels) ? push.active_channels : [];
      if (push.configured && push.enabled) {
        let badgeTxt = '已启用';
        if (activeChs.length === 1) {
          badgeTxt = `${activeChs[0]} 已启用`;
        } else if (activeChs.length === 2) {
          badgeTxt = `${activeChs[0]} + ${activeChs[1]}`;
        } else if (activeChs.length > 2) {
          badgeTxt = `已启用 ${activeChs.length} 个通道`;
        } else if (push.kind === 'both') {
          badgeTxt = 'Bark + PushPlus';
        } else if (push.kind === 'bark') {
          badgeTxt = 'Bark 已启用';
        } else if (push.kind === 'pushplus') {
          badgeTxt = 'PushPlus 已启用';
        }
        setTextIfChanged(pushBadge, badgeTxt);
        if (pushBadge.className !== 'badge-lg badge-violet') pushBadge.className = 'badge-lg badge-violet';
        const subPrefix = activeChs.length > 0 ? activeChs.join(' · ') : (push.token_masked || '已配置');
        setTextIfChanged($('kpiPushSub'), `${subPrefix} · 任务战报 & 掉线告警`);
      } else {
        setTextIfChanged(pushBadge, '未启用');
        if (pushBadge.className !== 'badge-lg badge-muted') pushBadge.className = 'badge-lg badge-muted';
        setTextIfChanged($('kpiPushSub'), '前往「通知推送」配置飞书、邮箱等通道');
      }

      const steps = ov.pipeline || [];
      setTextIfChanged($('pipelineCountBadge'), `${steps.filter((s) => s.done).length}/${steps.length}`);
      renderPipeline(steps, activeAcc ? activeAcc.id : '', 'overviewPipelineList', 'overviewPipeline');
      renderTrendChart(ov.trend_7d || []);
      renderLogTerminal($('overviewLogPreview'), ov.logs || [], 'miniLogs');
    } else if (state.view === 'pipeline') {
      renderPeriodicSummaries(ov);
      renderPipeline(ov.pipeline || [], activeAcc ? activeAcc.id : '', 'fullPipelineList', 'fullPipeline');
    } else if (state.view === 'accounts') {
      renderAccounts(accounts);
    } else if (state.view === 'logs') {
      renderLogsAccountStrip(accounts);
      loadFullLogs();
    }
  }

  function bindPipelineClicks(elId) {
    const el = $(elId);
    if (!el || el.dataset.boundClick) return;
    el.dataset.boundClick = '1';
    el.addEventListener('click', (e) => {
      const btn = e.target.closest('[data-step]');
      if (btn) triggerSingleStep(btn.dataset.id, btn.dataset.step);
    });
  }

  function renderPipeline(steps, accountId, targetId, sigKey) {
    bindPipelineClicks(targetId);
    const sig = JSON.stringify([accountId, steps]);
    if (state.sigs[sigKey] === sig) return;
    state.sigs[sigKey] = sig;

    const html = steps.map((st, idx) => {
      const isSyncing = st.done && String(st.message || '').includes('同步');
      const iconCls = isSyncing ? 'syncing' : (st.done ? 'done' : (st.status === 'failed' ? 'failed' : 'pending'));
      const iconChar = isSyncing ? '⏳' : (st.done ? '✓' : (st.status === 'failed' ? '!' : (idx + 1)));
      const canRerun = st.key !== 'blog' && !!accountId;
      return `
        <div class="step-row">
          <div class="step-left">
            <span class="step-icon ${iconCls}">${iconChar}</span>
            <div style="min-width:0">
              <div class="step-title">${esc(st.name)} <span class="muted-text">· ${esc(st.mode)}</span></div>
              <div class="step-msg" title="${esc(st.message)}">${esc(st.message)}</div>
            </div>
          </div>
          <div class="step-right">
            <span class="reward-tag">${esc(st.reward)}</span>
            ${canRerun ? `<button class="btn btn-secondary btn-sm" data-step="${esc(st.key)}" data-id="${esc(accountId)}">重跑</button>` : ''}
          </div>
        </div>
      `;
    }).join('');
    $(targetId).innerHTML = html;
  }

  function renderTrendChart(series) {
    const box = $('trendChartBox');
    const sig = JSON.stringify(series);
    if (state.sigs.trend === sig) return;
    state.sigs.trend = sig;
    if (!series.length) {
      box.innerHTML = '<div class="muted-text" style="padding:60px 0;width:100%;text-align:center">等待首次积分快照数据…</div>';
      return;
    }
    const vals = series.map((p) => p.points);
    const minVal = Math.min(...vals);
    const maxVal = Math.max(...vals);
    const pad = Math.max(20, Math.round((maxVal - minVal) * 0.28));
    const lo = Math.max(0, minVal - pad);
    const hi = maxVal + pad;
    const w = 480, h = 210, padX = 34, padY = 26, plotW = w - padX * 2, plotH = h - padY * 2;

    const pts = series.map((p, i) => {
      const x = padX + (series.length === 1 ? plotW / 2 : (i / (series.length - 1)) * plotW);
      const ratio = hi === lo ? 0.5 : (p.points - lo) / (hi - lo);
      const y = padY + plotH - ratio * plotH;
      return { ...p, x, y };
    });

    const linePath = pts.map((p, i) => `${i === 0 ? 'M' : 'L'}${p.x.toFixed(1)},${p.y.toFixed(1)}`).join(' ');
    const areaPath = `${linePath} L${pts[pts.length - 1].x.toFixed(1)},${(padY + plotH).toFixed(1)} L${pts[0].x.toFixed(1)},${(padY + plotH).toFixed(1)} Z`;
    const gridYs = [0, 0.33, 0.66, 1].map((r) => (padY + plotH * r).toFixed(1));

    box.innerHTML = `
      <svg viewBox="0 0 ${w} ${h}" preserveAspectRatio="none">
        <defs>
          <linearGradient id="cgArea" x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stop-color="#22d3ee" stop-opacity="0.32"/>
            <stop offset="100%" stop-color="#10b981" stop-opacity="0.0"/>
          </linearGradient>
          <linearGradient id="cgStroke" x1="0" y1="0" x2="1" y2="0">
            <stop offset="0%" stop-color="#22d3ee"/>
            <stop offset="100%" stop-color="#10b981"/>
          </linearGradient>
        </defs>
        ${gridYs.map((y) => `<line x1="${padX}" y1="${y}" x2="${w - padX}" y2="${y}" stroke="rgba(148,163,184,0.12)" stroke-dasharray="3,4"></line>`).join('')}
        <path d="${areaPath}" fill="url(#cgArea)"></path>
        <path d="${linePath}" fill="none" stroke="url(#cgStroke)" stroke-width="2.6" stroke-linecap="round" stroke-linejoin="round"></path>
        ${pts.map((p) => `
          <circle cx="${p.x.toFixed(1)}" cy="${p.y.toFixed(1)}" r="4" fill="#10b981" stroke="#070b14" stroke-width="1.8">
            <title>${esc(p.date)}: ${p.points} 积分</title>
          </circle>
          <text x="${p.x.toFixed(1)}" y="${h - 4}" fill="#64748b" font-size="11" text-anchor="middle">${esc(p.label)}</text>
        `).join('')}
        <text x="${pts[pts.length - 1].x.toFixed(1)}" y="${Math.max(15, pts[pts.length - 1].y - 10).toFixed(1)}" fill="#34d399" font-size="12" font-weight="700" text-anchor="middle">${pts[pts.length - 1].points.toLocaleString()}</text>
      </svg>
    `;
  }

  function normalizeLogTag(rawTag) {
    const raw = String(rawTag || 'sys').trim();
    const low = raw.toLowerCase();
    switch (low) {
      case 'keepalive-bg':
      case 'keepalive-now':
      case 'keepalive':
      case '保活':
      case 'autokeepalive':
        return { label: '保活', cls: 'tag-ka' };
      case 'daily':
      case '日常':
        return { label: '日常', cls: 'tag-daily' };
      case 'weekly':
      case '周常':
        return { label: '周常', cls: 'tag-weekly' };
      case 'monthly':
      case '月度':
        return { label: '月度', cls: 'tag-monthly' };
      case '任务':
      case 'task':
      case 'run':
        return { label: '任务', cls: 'tag-task' };
      case 'step':
      case '单步':
        return { label: '单步', cls: 'tag-daily' };
      case '定时':
      case 'scheduler-v2':
        return { label: '定时', cls: 'tag-sched' };
      case '推送':
      case 'push':
      case 'bark':
      case 'pushplus':
        return { label: '推送', cls: 'tag-push' };
      case '登录':
      case 'login':
      case 'manual-login':
      case '自动登录':
      case 'auth':
      case 'logout':
        return { label: '登录', cls: 'tag-auth' };
      default:
        return { label: raw === 'system' || raw === 'sys' ? '系统' : raw, cls: 'tag-sys' };
    }
  }

  function renderLogTerminal(container, entries, sigKey) {
    const isMini = container === $('overviewLogPreview');
    const tail = entries.slice(isMini ? -35 : -250);
    if (sigKey) {
      const sig = JSON.stringify(tail.map((e) => `${e.time || ''}|${e.tag || ''}|${e.level || ''}|${e.message || e.raw || ''}`));
      if (state.sigs[sigKey] === sig) return;
      state.sigs[sigKey] = sig;
    }
    const html = tail.map((e) => {
      const timeStr = e.time ? (e.time.split(' ')[1] || e.time) : '';
      const rawMsg = String(e.message || e.raw || '');
      const tagInfo = normalizeLogTag(e.tag);
      const cls = 'log-' + (e.level || 'info');
      const isBanner = rawMsg.includes('━━') || rawMsg.includes('────');
      const isSub = !isBanner && rawMsg.startsWith('  ');
      const lineCls = 'log-line' + (isBanner ? ' log-line-banner' : '') + (isSub ? ' log-line-sub' : '');
      const displayMsg = isSub ? rawMsg.trimStart() : rawMsg;
      return `<div class="${lineCls}"><span class="log-ts">${esc(timeStr)}</span><span class="log-tag ${tagInfo.cls}">${esc(tagInfo.label)}</span><span class="log-msg ${cls}">${esc(displayMsg)}</span></div>`;
    }).join('');
    container.innerHTML = html || '<div class="muted-text">暂无日志输出…</div>';
    if (state.logAutoScroll || isMini) {
      container.scrollTop = container.scrollHeight;
    }
  }

  function bindAccountsGridEvents() {
    const grid = $('accountsGrid');
    if (!grid || grid.dataset.boundEvents) return;
    grid.dataset.boundEvents = '1';
    grid.addEventListener('change', async (e) => {
      const el = e.target.closest('[data-ka-toggle]');
      if (!el) return;
      try {
        await api('/api/accounts/autokeepalive', {
          method: 'POST',
          body: JSON.stringify({ id: el.dataset.kaToggle, enabled: el.checked }),
        });
        state.sigs.accounts = '';
        toast('已更新自动保活开关', 'ok');
      } catch (err) {
        el.checked = !el.checked;
        toast('更新失败：' + err.message, 'err');
      }
    });
    grid.addEventListener('click', async (e) => {
      const bLogin = e.target.closest('[data-acc-login]');
      if (bLogin) return startChromeManualLogin(bLogin.dataset.accLogin, false);

      const bGc = e.target.closest('[data-acc-gitcode]');
      if (bGc) {
        const list = (state.overview && state.overview.accounts) || [];
        const acc = list.find((x) => x.id === bGc.dataset.accGitcode);
        if (acc) openGitCodeModal(acc);
        return;
      }

      const bKa = e.target.closest('[data-acc-ka]');
      if (bKa) return triggerKeepAlive(bKa.dataset.accKa);

      const bPwd = e.target.closest('[data-acc-pwd]');
      if (bPwd) {
        const list = (state.overview && state.overview.accounts) || [];
        const acc = list.find((x) => x.id === bPwd.dataset.accPwd) || { id: bPwd.dataset.accPwd };
        return openSavePasswordModal(acc);
      }

      const bRemark = e.target.closest('[data-acc-remark]');
      if (bRemark) return openRemarkModal(bRemark.dataset.accRemark, bRemark.dataset.cur);

      const bDel = e.target.closest('[data-acc-del]');
      if (bDel) {
        if (!confirm(`确定删除账号 ${bDel.dataset.accDel} 吗？`)) return;
        await api('/api/accounts/remove', { method: 'POST', body: JSON.stringify({ id: bDel.dataset.accDel }) });
        if (state.selectedAccount === bDel.dataset.accDel) state.selectedAccount = '';
        state.sigs.accounts = '';
        toast('账号已删除', 'ok');
        await refreshOverview();
      }
    });
  }

  // ===== Accounts View =====
  function renderAccounts(accounts) {
    bindAccountsGridEvents();
    const grid = $('accountsGrid');
    const sig = JSON.stringify(accounts);
    if (state.sigs.accounts === sig) return;
    state.sigs.accounts = sig;

    if (!accounts.length) {
      grid.innerHTML = '<div class="card muted-text">还没有华为云账号，点击右上角「+ 添加华为云账号」直接通过 Chrome 登录即可。</div>';
      return;
    }
    grid.innerHTML = accounts.map((a) => {
      const sso = a.sso || {};
      const statusPill = a.alive
        ? (sso.sso_alive ? '<span class="badge badge-emerald">在线 · auth=201</span>' : '<span class="badge badge-amber">成长中心在线</span>')
        : '<span class="badge badge-red">离线 · 需重登</span>';
      let gcSummary = '未配置';
      if (a.gitcode_user) {
        if (a.gitcode_bind_state === 'bound') gcSummary = `${a.gitcode_user} (已绑定)`;
        else if (a.gitcode_bind_state === 'unbound') gcSummary = `${a.gitcode_user} (未绑定)`;
        else if (a.gitcode_bind_state === 'mismatch') gcSummary = `${a.gitcode_user} (不一致)`;
        else gcSummary = a.gitcode_user;
      }
      return `
        <div class="account-card">
          <div class="account-head">
            <div>
              <div class="account-title">${esc(a.remark || a.username || a.id)}</div>
              <div class="account-sub">ID: ${esc(a.id)} ${a.username ? '· ' + esc(a.username) : ''}</div>
            </div>
            ${statusPill}
          </div>
          <div class="account-kv">
            <div><span>当前积分</span><strong>${a.beans >= 0 ? a.beans : '—'}</strong></div>
            <div><span>GitCode 绑定</span><strong>${esc(gcSummary)}</strong></div>
            <div><span>上次检查</span><strong>${esc(a.last_check || '从未')}</strong></div>
            <div><span>SSO 触活</span><strong>${esc(sso.updated_at || '等待周期')}</strong></div>
          </div>
          <label class="switch-inline">
            <span title="按「定时巡航」配置的间隔自动保活当前账号">启用后台自动保活</span>
            <span class="switch-toggle">
              <input type="checkbox" data-ka-toggle="${esc(a.id)}" ${a.auto_keep_alive ? 'checked' : ''}>
              <span class="switch-slider"></span>
            </span>
          </label>
          <div class="btn-group">
            <button class="btn btn-primary btn-sm" data-acc-login="${esc(a.id)}">Chrome 重登</button>
            <button class="btn btn-secondary btn-sm" data-acc-gitcode="${esc(a.id)}">GitCode</button>
            <button class="btn btn-secondary btn-sm" data-acc-ka="${esc(a.id)}">立即保活</button>
            <button class="btn btn-secondary btn-sm" data-acc-pwd="${esc(a.id)}">保存密码</button>
            <button class="btn btn-ghost btn-sm" data-acc-remark="${esc(a.id)}" data-cur="${esc(a.remark || '')}">备注</button>
            <button class="btn btn-ghost btn-sm danger-text" data-acc-del="${esc(a.id)}">删除</button>
          </div>
        </div>
      `;
    }).join('');
  }

  // ===== Actions & Modals =====
  $('accountSelector').addEventListener('change', () => {
    state.selectedAccount = $('accountSelector').value;
    refreshOverview();
  });

  $('autostartToggle').addEventListener('change', async () => {
    const enabled = $('autostartToggle').checked;
    try {
      const res = await api('/api/tray/autostart', {
        method: 'POST',
        body: JSON.stringify({ enabled }),
      });
      $('autostartToggle').checked = !!res.enabled;
      toast(res.enabled ? '已开启 Windows 开机自启' : '已关闭开机自启', 'ok');
    } catch (e) {
      $('autostartToggle').checked = !enabled;
      toast('设置自启失败：' + e.message, 'err');
    }
  });

  async function triggerKeepAlive(id = '') {
    toast('正在主动触活 authui SSO 与成长中心…');
    try {
      const res = await api('/api/keepalive/trigger', {
        method: 'POST',
        body: JSON.stringify({ id }),
        timeoutMs: 60000,
      });
      toast(res.message || '保活完成', res.ok ? 'ok' : 'err');
      await refreshOverview();
    } catch (e) {
      toast('保活失败：' + e.message, 'err');
    }
  }

  async function triggerSingleStep(id, step) {
    try {
      const res = await api('/api/tasks/step', {
        method: 'POST',
        body: JSON.stringify({ id, step }),
      });
      toast(res.msg || '已启动单步任务', 'ok');
      await refreshOverview();
    } catch (e) {
      toast('启动失败：' + e.message, 'err');
    }
  }

  async function runAccountTask(id, name) {
    try {
      const res = await api(`/api/accounts/run?id=${encodeURIComponent(id)}&name=${encodeURIComponent(name)}`, {
        method: 'POST',
        timeoutMs: 60000,
      });
      if (res.error) throw new Error(res.error);
      toast(res.msg || '任务已启动', 'ok');
      await refreshOverview();
    } catch (e) {
      toast('执行失败：' + e.message, 'err');
    }
  }

  $('btnTriggerKeepalive').addEventListener('click', () => triggerKeepAlive(state.selectedAccount));
  $('btnRunAllDaily').addEventListener('click', () => runAccountTask('all', 'daily'));
  $('btnRunDailySingle').addEventListener('click', () => {
    if (!state.selectedAccount) return toast('请先添加账号', 'err');
    runAccountTask(state.selectedAccount, 'daily');
  });
  $('btnRunWeeklySingle').addEventListener('click', () => {
    if (!state.selectedAccount) return toast('请先添加账号', 'err');
    runAccountTask(state.selectedAccount, 'weekly');
  });
  $('btnRunCloudPractice').addEventListener('click', () => {
    if (!state.selectedAccount) return toast('请先添加账号', 'err');
    runAccountTask(state.selectedAccount, 'cloud-practice');
  });
  $('btnRunGalleryPublish').addEventListener('click', () => {
    if (!state.selectedAccount) return toast('请先添加账号', 'err');
    runAccountTask(state.selectedAccount, 'gallery-publish');
  });
  $('btnRefreshBeans').addEventListener('click', () => {
    if (!state.selectedAccount) return toast('请先添加账号', 'err');
    runAccountTask(state.selectedAccount, 'beans');
  });

  $('btnQuickAddOrLogin').addEventListener('click', () => {
    if (state.selectedAccount) {
      startChromeManualLogin(state.selectedAccount, false);
    } else {
      openAddAccountModal();
    }
  });
  $('btnQuickGitCode').addEventListener('click', () => {
    const accounts = (state.overview && state.overview.accounts) || [];
    const acc = accounts.find((x) => x.id === state.selectedAccount) || accounts[0];
    if (!acc) return toast('请先添加华为云账号', 'err');
    openGitCodeModal(acc);
  });
  $('btnOpenAddAccount').addEventListener('click', openAddAccountModal);

  function openAddAccountModal() {
    openModal('添加华为云账号', `
      <div class="inline-alert info">推荐直接点「Chrome 直接登录」，无需填账密即可在弹出窗口完成扫码/短信/账密登录并自动入库。</div>
      <div class="field">
        <label>华为云账号 / 手机号 / 邮箱（浏览器登录可留空）</label>
        <input id="addPhoneInput" placeholder="例如：13800138000 或留空自动识别">
      </div>
      <div class="field">
        <label>密码（可选）</label>
        <input id="addPwdInput" type="password" placeholder="可选，留空仅保存会话">
      </div>
      <div class="btn-group">
        <button id="mChromeAddBtn" class="btn btn-primary">Chrome 直接登录 (推荐)</button>
        <button id="mCloseBtn" class="btn btn-ghost">取消</button>
      </div>
    `);
    $('mCloseBtn').onclick = closeModal;
    $('mChromeAddBtn').onclick = () => {
      const id = $('addPhoneInput').value.trim();
      const pwd = $('addPwdInput').value;
      startChromeManualLogin(id, true, pwd);
    };
  }

  async function startChromeManualLogin(id, autoDetect, password = '') {
    const plat = (state.overview && state.overview.app && state.overview.app.platform) || '';
    const isLinux = plat.startsWith('linux/');
    const vncBtn = isLinux
      ? '<a class="btn btn-primary btn-sm" href="/vnc/" target="_blank" rel="noopener">打开远程桌面 (noVNC) 扫码</a>'
      : '';
    const tipText = isLinux
      ? '已在服务器虚拟桌面启动 Chrome 打开华为云登录页，请点击下方「打开远程桌面 (noVNC) 扫码」完成登录，成功后无需手动关闭窗口，等待 3~6 秒自动保存会话。'
      : '正在唤醒本机 Chrome 打开华为云登录页… 登录成功后请勿手动关闭窗口，等待 3~6 秒自动保存会话。';
    openModal('Chrome 浏览器登录引导', `
      <div class="inline-alert info" id="chromeLoginMsg">${tipText}</div>
      <div class="btn-group">
        ${vncBtn}
        <button class="btn btn-ghost" onclick="document.getElementById('modalCloseBtn').click()">后台等待</button>
      </div>
    `);
    try {
      const body = { id: id || '', auto_detect: !!autoDetect && !id };
      if (password) body.password = password;
      const res = await api('/api/accounts/manual-login', {
        method: 'POST',
        body: JSON.stringify(body),
        timeoutMs: 30 * 60 * 1000,
      });
      if (!res.ok) throw new Error(res.error || '未完成登录');
      toast(`✅ 登录成功：${res.username || res.id}`, 'ok');
      if (res.id) state.selectedAccount = res.id;
      closeModal();
      await refreshOverview();
    } catch (e) {
      const msgEl = $('chromeLoginMsg');
      if (msgEl) {
        msgEl.className = 'inline-alert error';
        msgEl.textContent = '登录失败：' + e.message;
      }
    }
  }

  function openSavePasswordModal(accOrId) {
    const acc = typeof accOrId === 'string' ? { id: accOrId } : (accOrId || {});
    const id = acc.id || '';
    const loginDefault = acc.login_account || acc.phone || acc.username || id;
    openModal('保存华为云登录凭据', `
      <div class="inline-alert info">保存后当会话过期时，后台会先尝试用本机 Chrome 自动填账密重登；仅触发短信/滑块或密码错误时才会推送手机告警。</div>
      <div class="field">
        <label>登录账号（手机号 / 华为账号名 / 邮箱）</label>
        <input id="saveLoginAccountVal" value="${esc(loginDefault)}" placeholder="例如：13800138000 或 hw_0086...">
      </div>
      <div class="field">
        <label>华为云登录密码</label>
        <input id="savePwdVal" type="password" placeholder="输入密码（仅存在本机）">
      </div>
      <div class="btn-group">
        <button id="savePwdSubmit" class="btn btn-primary">保存凭据</button>
        <button id="savePwdCancel" class="btn btn-ghost">取消</button>
      </div>
    `);
    $('savePwdCancel').onclick = closeModal;
    $('savePwdSubmit').onclick = async () => {
      const login_account = $('saveLoginAccountVal').value.trim();
      const pw = $('savePwdVal').value;
      const r = await api('/api/accounts/set-password', { method: 'POST', body: JSON.stringify({ id, login_account, password: pw }) });
      if (r.error) return toast(r.error, 'err');
      toast('账号与密码已保存', 'ok');
      closeModal();
      refreshOverview();
    };
  }

  function openRemarkModal(id, cur) {
    openModal('修改账号备注', `
      <div class="field">
        <label>账号 ${esc(id)} 备注名称</label>
        <input id="remarkInput" value="${esc(cur)}" placeholder="例如：主号 / 云电脑挂机">
      </div>
      <div class="btn-group">
        <button id="remarkSave" class="btn btn-primary">保存</button>
      </div>
    `);
    $('remarkSave').onclick = async () => {
      const r = await api('/api/accounts/remark', { method: 'POST', body: JSON.stringify({ id, remark: $('remarkInput').value }) });
      if (r.error) return toast(r.error, 'err');
      toast('备注已更新', 'ok');
      closeModal();
      refreshOverview();
    };
  }

  function renderBindBanner(st, msg, uname) {
    if (st === 'bound') {
      return `<div class="inline-alert ok" id="gcBindBanner">✓ 已绑定到华为云（${esc(uname || '已关联')}），Issue / Star 会计入任务</div>`;
    }
    if (st === 'unbound') {
      return `<div class="inline-alert warn" id="gcBindBanner">⚠ ${esc(msg || 'GitCode 尚未绑定到华为云，Issue / Star 不会计入成长中心')}</div>`;
    }
    if (st === 'mismatch' || st === 'error') {
      return `<div class="inline-alert error" id="gcBindBanner">❗ ${esc(msg || '绑定状态异常')}</div>`;
    }
    return `<div class="inline-alert info" id="gcBindBanner">${esc(msg || '点击「重新查询」可实时核对华为云绑定状态')}</div>`;
  }

  function openGitCodeModal(acc) {
    const plat = (state.overview && state.overview.app && state.overview.app.platform) || '';
    const isLinux = plat.startsWith('linux/');
    const vncBtn = isLinux
      ? '<a class="btn btn-secondary btn-sm" href="/vnc/" target="_blank" rel="noopener">打开远程桌面 (noVNC)</a>'
      : '';
    openModal('GitCode 账号与绑定管理', `
      <p class="muted-text" style="margin:0 0 12px">存一份账密，会话失效时自动重登，提 Issue / Star 就不会断</p>
      <div id="gcBindBox">${renderBindBanner(acc.gitcode_bind_state, acc.gitcode_bind_msg, acc.gitcode_user)}</div>
      <div class="btn-group" style="margin-bottom:14px">
        <button type="button" id="gcCheckBindBtn" class="btn btn-secondary btn-sm">重新查询绑定状态</button>
        <button type="button" id="gcHarmonyBindBtn" class="btn btn-ghost btn-sm">鸿蒙一键绑定</button>
      </div>
      <div class="field">
        <label for="gcUserInput">GitCode 用户名</label>
        <input id="gcUserInput" value="${esc(acc.gitcode_user || '')}" placeholder="输入 GitCode 用户名（建议非手机号）">
      </div>
      <div class="field">
        <label for="gcPassInput">GitCode 密码</label>
        <input id="gcPassInput" type="password" placeholder="${acc.gitcode_pass_saved ? '已保存密码，留空保持不变' : '输入 GitCode 密码'}">
      </div>
      <div id="gcActionMsg" class="inline-alert info hidden"></div>
      <div class="btn-group">
        <button type="button" id="gcSaveLoginBtn" class="btn btn-primary">保存并登录</button>
        ${vncBtn}
        <button type="button" id="gcCloseBtn" class="btn btn-ghost">关闭</button>
      </div>
    `);

    $('gcCloseBtn').onclick = closeModal;
    $('gcCheckBindBtn').onclick = async () => {
      const box = $('gcBindBox');
      box.innerHTML = '<div class="inline-alert info">正在向华为云查询绑定状态…</div>';
      try {
        const res = await api(`/api/accounts/gitcode/bindstate?id=${encodeURIComponent(acc.id)}`);
        const uname = (res.binding && res.binding.gitcode_username) || $('gcUserInput').value.trim() || acc.gitcode_user;
        box.innerHTML = renderBindBanner(res.state, res.msg, uname);
        refreshOverview();
      } catch (e) {
        box.innerHTML = renderBindBanner('error', e.message, '');
      }
    };
    $('gcHarmonyBindBtn').onclick = async () => {
      $('gcHarmonyBindBtn').disabled = true;
      toast('正在打开鸿蒙绑定流程，请在弹出的 Chrome 中按提示确认…');
      try {
        const res = await api(`/api/accounts/run?id=${encodeURIComponent(acc.id)}&name=harmony-bind`, {
          method: 'POST', timeoutMs: 300000,
        });
        if (res.error) throw new Error(res.error);
        toast('鸿蒙绑定流程已完成', 'ok');
        $('gcCheckBindBtn').click();
      } catch (e) {
        toast('绑定失败：' + e.message, 'err');
      } finally {
        if ($('gcHarmonyBindBtn')) $('gcHarmonyBindBtn').disabled = false;
      }
    };
    $('gcSaveLoginBtn').onclick = async () => {
      const user = $('gcUserInput').value.trim();
      const password = $('gcPassInput').value;
      const msgEl = $('gcActionMsg');
      msgEl.className = 'inline-alert info';
      msgEl.textContent = isLinux
        ? '正在验证并登录 GitCode（若触发滑块，请点下方「打开远程桌面 (noVNC)」查看并完成）…'
        : '正在验证并登录 GitCode（若触发滑块请在弹出的 Chrome 中完成）…';
      msgEl.classList.remove('hidden');
      $('gcSaveLoginBtn').disabled = true;
      try {
        const saveRes = await api('/api/accounts/gitcode', {
          method: 'POST',
          body: JSON.stringify({ id: acc.id, user, password }),
        });
        if (saveRes.error) throw new Error(saveRes.error);

        const loginRes = await api(`/api/accounts/run?id=${encodeURIComponent(acc.id)}&name=gitcode`, {
          method: 'POST', timeoutMs: 240000,
        });
        if (loginRes.error) throw new Error(loginRes.error);

        if (loginRes.gitcode_username) $('gcUserInput').value = loginRes.gitcode_username;
        msgEl.className = 'inline-alert ok';
        msgEl.textContent = `✅ GitCode 登录成功：${loginRes.gitcode_username || user}`;
        toast('GitCode 账号已保存并登录成功', 'ok');
        $('gcCheckBindBtn').click();
        await refreshOverview();
      } catch (e) {
        msgEl.className = 'inline-alert error';
        msgEl.textContent = '❗ ' + e.message;
        toast(e.message, 'err');
        if (/密码错误|用户名或密码/.test(e.message) && $('gcPassInput')) {
          $('gcPassInput').value = '';
          $('gcPassInput').placeholder = '密码错误，请重新输入 GitCode 密码';
          $('gcPassInput').classList.add('input-error');
          $('gcPassInput').focus();
          $('gcPassInput').oninput = () => $('gcPassInput').classList.remove('input-error');
        }
      } finally {
        if ($('gcSaveLoginBtn')) $('gcSaveLoginBtn').disabled = false;
      }
    };
  }

  // ===== Unified Cruise Scheduler =====
  async function loadScheduler() {
    try {
      const cfg = await api('/api/scheduler/config');
      state.scheduler = cfg;
      if ($('cruiseWeeklyCheck')) $('cruiseWeeklyCheck').checked = cfg.auto_sync_weekly !== false;
      if ($('cruiseMonthlyCheck')) $('cruiseMonthlyCheck').checked = cfg.auto_sync_monthly !== false;
      if ($('cruiseSilentSkipCheck')) $('cruiseSilentSkipCheck').checked = cfg.silent_on_all_skipped !== false;

      const tasks = cfg.tasks || [];
      const dailyTask = tasks.find((t) => t.name === 'daily') || { schedules: [] };
      const dailyList = (dailyTask.schedules || []).slice().sort((a, b) => String(a.time || '').localeCompare(String(b.time || '')));

      const container = $('cruiseScheduleList');
      if (container) {
        if (!dailyList.length) {
          container.innerHTML = '<div class="muted-text" style="padding:14px 4px">暂未配置每日巡航时间，点击右上角「+ 添加时间点」（推荐 09:00）。</div>';
        } else {
          container.innerHTML = dailyList.map((s, idx) => {
            const accTxt = (!s.accounts || !s.accounts.length || (s.accounts.length === 1 && s.accounts[0] === 'all'))
              ? '全部账号'
              : s.accounts.join(', ');
            const roleTag = idx === 0 ? '主巡航' : '兜底补漏';
            const roleSub = idx === 0
              ? `每天 · ${accTxt} · 执行日常并按开关补齐周/月`
              : `每天 · ${accTxt} · 仅补漏未完成项（全完成自动跳过）`;
            return `
              <div class="cruise-time-row ${s.enabled ? '' : 'paused'}">
                <div class="cruise-time-left">
                  <span class="cruise-clock">${esc(s.time || '--:--')}</span>
                  <div class="cruise-time-meta">
                    <span class="cruise-time-tag">${roleTag}</span>
                    <span class="cruise-time-sub">${esc(roleSub)}</span>
                  </div>
                </div>
                <div class="cruise-time-right">
                  <label class="switch-toggle" title="${s.enabled ? '已启用，点击暂停' : '已暂停，点击启用'}">
                    <input type="checkbox" data-sch-tog="daily|${esc(s.id)}" ${s.enabled ? 'checked' : ''}>
                    <span class="switch-slider"></span>
                  </label>
                  <button class="btn btn-sm btn-ghost danger-text" data-sch-del="daily|${esc(s.id)}">删</button>
                </div>
              </div>
            `;
          }).join('');
        }

        container.querySelectorAll('[data-sch-tog]').forEach((inp) => {
          inp.onchange = async () => {
            const [task_name, schedule_id] = inp.dataset.schTog.split('|');
            await api('/api/scheduler/schedule/toggle', { method: 'POST', body: JSON.stringify({ task_name, schedule_id }) });
            loadScheduler();
          };
        });
        container.querySelectorAll('[data-sch-del]').forEach((b) => {
          b.onclick = async () => {
            const [task_name, schedule_id] = b.dataset.schDel.split('|');
            await api('/api/scheduler/schedule/delete', { method: 'POST', body: JSON.stringify({ task_name, schedule_id }) });
            toast('已删除巡航时间点', 'ok');
            loadScheduler();
          };
        });
      }

      // Check legacy separate weekly/monthly schedules for 1-click cleanup
      const legacyItems = [];
      tasks.forEach((t) => {
        if (t.name === 'weekly' || t.name === 'monthly') {
          (t.schedules || []).forEach((s) => legacyItems.push({ task_name: t.name, schedule_id: s.id }));
        }
      });
      const legacyStrip = $('legacyPeriodicStrip');
      if (legacyStrip) {
        legacyStrip.classList.toggle('hidden', legacyItems.length === 0);
        if (legacyItems.length > 0 && $('legacyPeriodicText')) {
          $('legacyPeriodicText').textContent = `检测到 ${legacyItems.length} 条旧版独立周/月定时规则`;
        }
        if ($('btnCleanLegacySchedules')) {
          $('btnCleanLegacySchedules').onclick = async () => {
            for (const item of legacyItems) {
              await api('/api/scheduler/schedule/delete', { method: 'POST', body: JSON.stringify(item) });
            }
            toast('已清理旧版冗余规则，由统一巡航接管', 'ok');
            loadScheduler();
          };
        }
      }
    } catch (e) {
      toast('加载定时巡航失败：' + e.message, 'err');
    }
  }

  $('keepaliveSchedulePill').title = '点击调整保活间隔';
  $('keepaliveSchedulePill').addEventListener('click', () => switchView('scheduler'));

  document.querySelectorAll('#kaIntervalSeg .seg-btn').forEach((btn) => {
    btn.addEventListener('click', async () => {
      const val = parseInt(btn.dataset.kaMin, 10) || 15;
      syncKeepaliveSegUI(val);
      try {
        const res = await api('/api/keepalive/config', {
          method: 'POST',
          body: JSON.stringify({ interval_minutes: val }),
        });
        if (res.error) throw new Error(res.error);
        toast(`后台保活间隔已改为每 ${val} 分钟`, 'ok');
        await refreshOverview();
      } catch (e) {
        toast('保存失败：' + e.message, 'err');
        await refreshOverview();
      }
    });
  });

  async function saveCruiseSwitches() {
    const payload = {
      auto_sync_weekly: $('cruiseWeeklyCheck') ? $('cruiseWeeklyCheck').checked : true,
      auto_sync_monthly: $('cruiseMonthlyCheck') ? $('cruiseMonthlyCheck').checked : true,
      silent_on_all_skipped: $('cruiseSilentSkipCheck') ? $('cruiseSilentSkipCheck').checked : true,
    };
    try {
      const res = await api('/api/scheduler/periodic', {
        method: 'POST',
        body: JSON.stringify(payload),
      });
      if (res.error) throw new Error(res.error);
      toast('巡航内容配置已保存', 'ok');
    } catch (e) {
      toast('保存失败：' + e.message, 'err');
      loadScheduler();
    }
  }
  ['cruiseWeeklyCheck', 'cruiseMonthlyCheck', 'cruiseSilentSkipCheck'].forEach((id) => {
    if ($(id)) $(id).addEventListener('change', saveCruiseSwitches);
  });

  $('btnOpenAddSchedule').addEventListener('click', () => {
    openModal('添加每日巡航时间点', `
      <div class="field">
        <label>常用快捷时间</label>
        <div class="btn-group">
          <button type="button" class="btn btn-secondary btn-sm" data-preset-time="09:00">09:00 早间主跑</button>
          <button type="button" class="btn btn-secondary btn-sm" data-preset-time="12:30">12:30 午间补检</button>
          <button type="button" class="btn btn-secondary btn-sm" data-preset-time="20:00">20:00 晚间兜底</button>
        </div>
      </div>
      <div class="field">
        <label>自定义执行时间（24 小时制 HH:MM）</label>
        <input id="schTimeInput" value="09:00" placeholder="09:00">
        <div class="field-hint">到点后将自动按顺序执行每日任务，并根据右侧开关顺带补齐本周/本月未完成项。</div>
      </div>
      <div class="btn-group">
        <button id="schSubmitBtn" class="btn btn-primary">添加巡航时间点</button>
      </div>
    `);
    document.querySelectorAll('[data-preset-time]').forEach((b) => {
      b.onclick = () => { $('schTimeInput').value = b.dataset.presetTime; };
    });
    $('schSubmitBtn').onclick = async () => {
      const rawTime = $('schTimeInput').value.trim();
      const m = /^(\d{1,2}):(\d{2})$/.exec(rawTime);
      if (!m) return toast('请输入 24 小时制时间，例如 09:00', 'err');
      const hh = Number(m[1]), mm = Number(m[2]);
      if (hh < 0 || hh > 23 || mm < 0 || mm > 59) return toast('时间范围需在 00:00 ~ 23:59 之间', 'err');
      const time = String(hh).padStart(2, '0') + ':' + String(mm).padStart(2, '0');
      const schedule = {
        id: 'sch_' + Date.now(),
        time,
        weekday: 0,
        day: 0,
        accounts: ['all'],
        enabled: true,
      };
      const res = await api('/api/scheduler/schedule/add', { method: 'POST', body: JSON.stringify({ task_name: 'daily', schedule }) });
      if (res.error) return toast(res.error, 'err');
      toast(`已添加每日 ${time} 巡航时间点`, 'ok');
      closeModal();
      loadScheduler();
    };
  });

  // ===== Push Config (Scheme A: Multi-Channel Split View) =====
  const PUSH_CHANNELS = ['feishu', 'email', 'dingtalk', 'wecom', 'telegram', 'bark', 'pushplus'];
  const EMAIL_PRESETS = {
    qq: { host: 'smtp.qq.com', port: 465, ssl_mode: 'ssl' },
    '163': { host: 'smtp.163.com', port: 465, ssl_mode: 'ssl' },
    gmail: { host: 'smtp.gmail.com', port: 465, ssl_mode: 'ssl' },
    outlook: { host: 'smtp.office365.com', port: 587, ssl_mode: 'starttls' },
  };

  function selectPushChannel(ch) {
    if (!PUSH_CHANNELS.includes(ch)) ch = 'feishu';
    state.selectedPushChannel = ch;
    document.querySelectorAll('#pushChannelList .channel-item').forEach((btn) => {
      const active = btn.dataset.pushCh === ch;
      btn.classList.toggle('selected', active);
      btn.setAttribute('aria-selected', active ? 'true' : 'false');
    });
    PUSH_CHANNELS.forEach((id) => {
      const panel = $('pushPanel-' + id);
      if (panel) panel.classList.toggle('hidden', id !== ch);
    });
  }

  document.querySelectorAll('#pushChannelList .channel-item').forEach((btn) => {
    btn.addEventListener('click', () => {
      state.pushChannelAutoPicked = true;
      selectPushChannel(btn.dataset.pushCh);
    });
  });

  function setChannelStatusBadges(ch, detailBadgeId, configured, enabled) {
    const label = configured ? (enabled ? '已启用' : '已配置') : '未配置';
    const detailLabel = configured ? (enabled ? '已启用' : '已配置(暂停)') : '未配置';
    const listCls = 'badge ' + (configured && enabled ? 'badge-emerald' : (configured ? 'badge-cyan' : 'badge-muted'));
    const detailCls = 'badge ' + (configured && enabled ? 'badge-emerald' : (configured ? 'badge-cyan' : 'badge-muted'));
    const listEl = $('listBadge-' + ch);
    if (listEl) {
      listEl.textContent = label;
      listEl.className = listCls;
    }
    const detailEl = $(detailBadgeId);
    if (detailEl) {
      detailEl.textContent = detailLabel;
      detailEl.className = detailCls;
    }
  }

  function applyEmailPreset(presetKey, force) {
    const p = EMAIL_PRESETS[presetKey];
    if (!p) return;
    if (force || !$('emailHostInput').value.trim()) {
      $('emailHostInput').value = p.host;
      $('emailPortInput').value = String(p.port);
      $('emailSslModeSelect').value = p.ssl_mode;
    }
  }

  if ($('emailPresetSelect')) {
    $('emailPresetSelect').addEventListener('change', () => {
      applyEmailPreset($('emailPresetSelect').value, true);
    });
  }
  if ($('emailSslModeSelect')) {
    $('emailSslModeSelect').addEventListener('change', () => {
      const mode = $('emailSslModeSelect').value;
      const curPort = Number($('emailPortInput').value);
      if (mode === 'ssl' && (!curPort || curPort === 587 || curPort === 25)) {
        $('emailPortInput').value = '465';
      } else if (mode === 'starttls' && (!curPort || curPort === 465 || curPort === 25)) {
        $('emailPortInput').value = '587';
      } else if (mode === 'none' && (!curPort || curPort === 465 || curPort === 587)) {
        $('emailPortInput').value = '25';
      }
    });
  }

  function readPushEventsPayload() {
    return {
      task_done: $('pushEventDoneCheck').checked,
      task_fail: $('pushEventFailCheck').checked,
      login_expired: $('pushEventExpiredCheck').checked,
    };
  }

  async function runPushTest(btnId, channel, defaultOkMsg) {
    const btn = $(btnId);
    const origTxt = btn ? btn.textContent : '';
    if (btn) {
      btn.disabled = true;
      btn.textContent = '发送中…';
    }
    try {
      const res = await api('/api/pushplus/test', { method: 'POST', body: JSON.stringify({ channel }) });
      if (res.error) return toast(res.error, 'err');
      toast(res.msg || defaultOkMsg, 'ok');
    } catch (e) {
      toast('测试推送失败：' + e.message, 'err');
    } finally {
      if (btn) {
        btn.disabled = false;
        btn.textContent = origTxt;
      }
    }
  }

  async function loadPushConfig() {
    try {
      const res = await api('/api/pushplus');
      const feishu = res.feishu || {};
      const email = res.email || {};
      const ding = res.dingtalk || {};
      const wecom = res.wecom || {};
      const tg = res.telegram || {};
      const bark = res.bark || {};
      const pp = res.pushplus || {};
      const ev = res.events || {};

      // Summary badge in left list header
      const activeCount = Number(res.active_count || 0);
      const sumBadge = $('pushActiveSummaryBadge');
      if (sumBadge) {
        sumBadge.textContent = activeCount > 0 ? `已启用 ${activeCount} 个` : '未启用';
        sumBadge.className = 'badge ' + (activeCount > 0 ? 'badge-emerald' : 'badge-muted');
      }

      // Feishu
      $('feishuEnabledCheck').checked = !!feishu.enabled;
      $('feishuMsgTypeSelect').value = feishu.msg_type === 'text' ? 'text' : 'card';
      $('feishuWebhookHint').textContent = feishu.has_webhook
        ? `当前地址：${feishu.webhook_masked}（留空保存保留原地址）`
        : '当前地址：尚未配置';
      $('feishuSecretHint').textContent = feishu.has_secret
        ? '当前状态：已配置签名校验密钥（留空保留原密钥）'
        : '未开启签名校验';
      $('feishuClearSecretWrap').classList.toggle('hidden', !feishu.has_secret);
      $('feishuClearSecretCheck').checked = false;
      setChannelStatusBadges('feishu', 'feishuStatusBadge', !!feishu.configured, !!feishu.enabled);

      // Email SMTP
      $('emailEnabledCheck').checked = !!email.enabled;
      const presetVal = email.preset || (email.host ? 'custom' : 'qq');
      $('emailPresetSelect').value = ['qq', '163', 'gmail', 'outlook', 'custom'].includes(presetVal) ? presetVal : 'custom';
      $('emailHostInput').value = email.host || (EMAIL_PRESETS[presetVal] ? EMAIL_PRESETS[presetVal].host : '');
      $('emailPortInput').value = String(email.port || (EMAIL_PRESETS[presetVal] ? EMAIL_PRESETS[presetVal].port : 465));
      $('emailSslModeSelect').value = ['ssl', 'starttls', 'none'].includes(email.ssl_mode) ? email.ssl_mode : 'ssl';
      $('emailUserInput').value = email.username || '';
      $('emailToInput').value = email.to || '';
      $('emailPassHint').textContent = email.has_password
        ? '当前授权码：已保存（留空保存即保留原授权码）'
        : '当前授权码：尚未配置（注意：不是邮箱登录密码）';
      setChannelStatusBadges('email', 'emailStatusBadge', !!email.configured, !!email.enabled);

      // DingTalk
      $('dingEnabledCheck').checked = !!ding.enabled;
      $('dingWebhookHint').textContent = ding.has_webhook
        ? `当前地址：${ding.webhook_masked}（留空保存保留原地址）`
        : '当前地址：尚未配置';
      $('dingSecretHint').textContent = ding.has_secret
        ? '当前状态：已配置加签密钥（留空保留原密钥）'
        : '未配置加签密钥';
      $('dingClearSecretWrap').classList.toggle('hidden', !ding.has_secret);
      $('dingClearSecretCheck').checked = false;
      setChannelStatusBadges('dingtalk', 'dingtalkStatusBadge', !!ding.configured, !!ding.enabled);

      // WeCom
      $('wecomEnabledCheck').checked = !!wecom.enabled;
      $('wecomWebhookHint').textContent = wecom.has_webhook
        ? `当前地址：${wecom.webhook_masked}（留空保存保留原地址）`
        : '当前地址：尚未配置';
      setChannelStatusBadges('wecom', 'wecomStatusBadge', !!wecom.configured, !!wecom.enabled);

      // Telegram
      $('tgEnabledCheck').checked = !!tg.enabled;
      $('tgChatIdInput').value = tg.chat_id || '';
      $('tgApiBaseInput').value = tg.api_base || 'https://api.telegram.org';
      $('tgTokenHint').textContent = tg.has_token
        ? `当前 Token：${tg.token_masked}（留空保存保留原 Token）`
        : '当前 Token：尚未配置';
      setChannelStatusBadges('telegram', 'telegramStatusBadge', !!tg.configured, !!tg.enabled);

      // Bark
      $('barkEnabledCheck').checked = !!bark.enabled;
      $('barkServerInput').value = bark.server || 'https://api.day.app';
      $('barkKeyHint').textContent = bark.has_key
        ? `当前 Key：${bark.key_masked}（留空保存即保留原 Key）`
        : '当前 Key：尚未配置';
      setChannelStatusBadges('bark', 'barkStatusBadge', !!bark.has_key, !!bark.enabled);

      // PushPlus
      $('ppEnabledCheck').checked = !!pp.enabled;
      $('ppTopicInput').value = pp.topic || '';
      $('ppTokenHint').textContent = pp.has_token
        ? `当前 Token：${pp.token_masked}（留空保存即保留原 Token）`
        : '当前 Token：尚未配置';
      setChannelStatusBadges('pushplus', 'ppStatusBadge', !!pp.has_token, !!pp.enabled);

      // Global events
      $('pushEventDoneCheck').checked = !!ev.task_done;
      $('pushEventFailCheck').checked = !!ev.task_fail;
      $('pushEventExpiredCheck').checked = !!ev.login_expired;

      // On first open, auto-select the first enabled channel (or default to feishu)
      if (!state.pushChannelAutoPicked) {
        state.pushChannelAutoPicked = true;
        const channelStates = [
          ['feishu', feishu.configured && feishu.enabled],
          ['email', email.configured && email.enabled],
          ['dingtalk', ding.configured && ding.enabled],
          ['wecom', wecom.configured && wecom.enabled],
          ['telegram', tg.configured && tg.enabled],
          ['bark', bark.has_key && bark.enabled],
          ['pushplus', pp.has_token && pp.enabled],
        ];
        const firstOn = channelStates.find((x) => x[1]);
        selectPushChannel(firstOn ? firstOn[0] : 'feishu');
      } else {
        selectPushChannel(state.selectedPushChannel);
      }
    } catch {}
  }

  $('feishuForm').addEventListener('submit', async (ev) => {
    ev.preventDefault();
    const res = await api('/api/pushplus/save', {
      method: 'POST',
      body: JSON.stringify({
        channel: 'feishu',
        feishu: {
          enabled: $('feishuEnabledCheck').checked,
          webhook_url: $('feishuWebhookInput').value.trim(),
          secret: $('feishuSecretInput').value.trim(),
          clear_secret: $('feishuClearSecretCheck').checked,
          msg_type: $('feishuMsgTypeSelect').value,
        },
        events: readPushEventsPayload(),
      }),
    });
    if (res.error) return toast(res.error, 'err');
    $('feishuWebhookInput').value = '';
    $('feishuSecretInput').value = '';
    toast('飞书配置已保存', 'ok');
    await loadPushConfig();
    await refreshOverview();
  });

  $('emailForm').addEventListener('submit', async (ev) => {
    ev.preventDefault();
    const portNum = parseInt($('emailPortInput').value, 10) || 465;
    const res = await api('/api/pushplus/save', {
      method: 'POST',
      body: JSON.stringify({
        channel: 'email',
        email: {
          enabled: $('emailEnabledCheck').checked,
          preset: $('emailPresetSelect').value,
          host: $('emailHostInput').value.trim(),
          port: portNum,
          ssl_mode: $('emailSslModeSelect').value,
          username: $('emailUserInput').value.trim(),
          password: $('emailPassInput').value.trim(),
          to: $('emailToInput').value.trim(),
        },
        events: readPushEventsPayload(),
      }),
    });
    if (res.error) return toast(res.error, 'err');
    $('emailPassInput').value = '';
    toast('邮箱 SMTP 配置已保存', 'ok');
    await loadPushConfig();
    await refreshOverview();
  });

  $('dingtalkForm').addEventListener('submit', async (ev) => {
    ev.preventDefault();
    const res = await api('/api/pushplus/save', {
      method: 'POST',
      body: JSON.stringify({
        channel: 'dingtalk',
        dingtalk: {
          enabled: $('dingEnabledCheck').checked,
          webhook_url: $('dingWebhookInput').value.trim(),
          secret: $('dingSecretInput').value.trim(),
          clear_secret: $('dingClearSecretCheck').checked,
        },
        events: readPushEventsPayload(),
      }),
    });
    if (res.error) return toast(res.error, 'err');
    $('dingWebhookInput').value = '';
    $('dingSecretInput').value = '';
    toast('钉钉配置已保存', 'ok');
    await loadPushConfig();
    await refreshOverview();
  });

  $('wecomForm').addEventListener('submit', async (ev) => {
    ev.preventDefault();
    const res = await api('/api/pushplus/save', {
      method: 'POST',
      body: JSON.stringify({
        channel: 'wecom',
        wecom: {
          enabled: $('wecomEnabledCheck').checked,
          webhook_url: $('wecomWebhookInput').value.trim(),
        },
        events: readPushEventsPayload(),
      }),
    });
    if (res.error) return toast(res.error, 'err');
    $('wecomWebhookInput').value = '';
    toast('企业微信配置已保存', 'ok');
    await loadPushConfig();
    await refreshOverview();
  });

  $('telegramForm').addEventListener('submit', async (ev) => {
    ev.preventDefault();
    const res = await api('/api/pushplus/save', {
      method: 'POST',
      body: JSON.stringify({
        channel: 'telegram',
        telegram: {
          enabled: $('tgEnabledCheck').checked,
          bot_token: $('tgTokenInput').value.trim(),
          chat_id: $('tgChatIdInput').value.trim(),
          api_base: $('tgApiBaseInput').value.trim(),
        },
        events: readPushEventsPayload(),
      }),
    });
    if (res.error) return toast(res.error, 'err');
    $('tgTokenInput').value = '';
    toast('Telegram 配置已保存', 'ok');
    await loadPushConfig();
    await refreshOverview();
  });

  $('barkForm').addEventListener('submit', async (ev) => {
    ev.preventDefault();
    const res = await api('/api/pushplus/save', {
      method: 'POST',
      body: JSON.stringify({
        channel: 'bark',
        bark_key: $('barkKeyInput').value.trim(),
        bark_server: $('barkServerInput').value.trim(),
        bark_enabled: $('barkEnabledCheck').checked,
        events: readPushEventsPayload(),
      }),
    });
    if (res.error) return toast(res.error, 'err');
    $('barkKeyInput').value = '';
    toast('Bark 配置已保存', 'ok');
    await loadPushConfig();
    await refreshOverview();
  });

  $('pushPlusForm').addEventListener('submit', async (ev) => {
    ev.preventDefault();
    const topicVal = $('ppTopicInput').value.trim();
    const res = await api('/api/pushplus/save', {
      method: 'POST',
      body: JSON.stringify({
        channel: 'pushplus',
        token: $('ppTokenInput').value.trim(),
        topic: topicVal,
        pushplus_enabled: $('ppEnabledCheck').checked,
        events: readPushEventsPayload(),
      }),
    });
    if (res.error) return toast(res.error, 'err');
    $('ppTokenInput').value = '';
    toast('PushPlus 配置已保存', 'ok');
    await loadPushConfig();
    await refreshOverview();
  });

  $('btnSavePushEvents').addEventListener('click', async () => {
    const res = await api('/api/pushplus/save', {
      method: 'POST',
      body: JSON.stringify({
        channel: 'events',
        events: readPushEventsPayload(),
      }),
    });
    if (res.error) return toast(res.error, 'err');
    toast('全局推送事件开关已保存', 'ok');
    await loadPushConfig();
  });

  $('btnTestFeishu').addEventListener('click', () => runPushTest('btnTestFeishu', 'feishu', '飞书测试推送已发送'));
  $('btnTestEmail').addEventListener('click', () => runPushTest('btnTestEmail', 'email', '测试邮件已发送'));
  $('btnTestDingtalk').addEventListener('click', () => runPushTest('btnTestDingtalk', 'dingtalk', '钉钉测试推送已发送'));
  $('btnTestWecom').addEventListener('click', () => runPushTest('btnTestWecom', 'wecom', '企业微信测试推送已发送'));
  $('btnTestTelegram').addEventListener('click', () => runPushTest('btnTestTelegram', 'telegram', 'Telegram 测试推送已发送'));
  $('btnTestBark').addEventListener('click', () => runPushTest('btnTestBark', 'bark', 'Bark 测试已发送'));
  $('btnTestPushPlus').addEventListener('click', () => runPushTest('btnTestPushPlus', 'pushplus', 'PushPlus 测试已发送'));

  async function clearPushChannel(channel, flagKey, label) {
    if (!confirm(`确认清空已保存的 ${label} 配置？`)) return;
    const payload = { channel };
    payload[flagKey] = true;
    const res = await api('/api/pushplus/save', { method: 'POST', body: JSON.stringify(payload) });
    if (res.error) return toast(res.error, 'err');
    toast(`已清空 ${label} 配置`, 'ok');
    await loadPushConfig();
    await refreshOverview();
  }

  $('btnClearFeishu').addEventListener('click', () => clearPushChannel('feishu', 'clear_feishu', '飞书'));
  $('btnClearEmail').addEventListener('click', () => clearPushChannel('email', 'clear_email', '邮箱 SMTP'));
  $('btnClearDingtalk').addEventListener('click', () => clearPushChannel('dingtalk', 'clear_dingtalk', '钉钉'));
  $('btnClearWecom').addEventListener('click', () => clearPushChannel('wecom', 'clear_wecom', '企业微信'));
  $('btnClearTelegram').addEventListener('click', () => clearPushChannel('telegram', 'clear_telegram', 'Telegram'));
  $('btnClearBark').addEventListener('click', () => clearPushChannel('bark', 'clear_bark', 'Bark'));
  $('btnClearPushPlus').addEventListener('click', () => clearPushChannel('pushplus', 'clear_pushplus', 'PushPlus'));

  // ===== Logs View =====
  let lastFilteredLogs = [];
  async function loadFullLogs() {
    try {
      const res = await api('/api/logs?name=service.log');
      const all = res.entries || [];
      const errCount = all.filter((e) => e.level === 'error' || e.level === 'warn').length;
      if ($('logErrorCountBadge')) {
        $('logErrorCountBadge').textContent = String(errCount);
        $('logErrorCountBadge').classList.toggle('hidden', errCount === 0);
      }
      const entries = all.filter((e) => {
        const tagInfo = normalizeLogTag(e.tag);
        const txt = ((e.tag || '') + ' ' + tagInfo.label + ' ' + (e.message || '')).toLowerCase();
        if (state.logFilter === 'keepalive' && !txt.includes('keepalive') && !txt.includes('保活') && !txt.includes('sso') && !txt.includes('自动登录') && !txt.includes('重登') && !txt.includes('巡检')) return false;
        if (state.logFilter === 'daily' && !txt.includes('daily') && !txt.includes('weekly') && !txt.includes('monthly') && !txt.includes('aidev') && !txt.includes('star') && !txt.includes('step') && !txt.includes('单步') && !txt.includes('定时') && !txt.includes('任务') && !txt.includes('日常') && !txt.includes('周常') && !txt.includes('月度') && !txt.includes('展览馆') && !txt.includes('鸿蒙') && !txt.includes('签到') && !txt.includes('补齐')) return false;
        if (state.logFilter === 'push' && !txt.includes('推送') && !txt.includes('bark') && !txt.includes('pushplus') && !txt.includes('飞书') && !txt.includes('邮箱') && !txt.includes('smtp') && !txt.includes('钉钉') && !txt.includes('企业微信') && !txt.includes('telegram')) return false;
        if (state.logFilter === 'error' && e.level !== 'error' && e.level !== 'warn') return false;
        if (state.logSearch && !txt.includes(state.logSearch.toLowerCase())) return false;
        return true;
      });
      lastFilteredLogs = entries;
      if ($('logCountBadge')) {
        $('logCountBadge').textContent = `显示 ${Math.min(entries.length, 250)} / ${entries.length} 条`;
      }
      renderLogTerminal($('fullLogTerminal'), entries, 'fullLogs');
    } catch {}
  }

  if ($('btnExportLogs')) {
    $('btnExportLogs').addEventListener('click', () => {
      const text = lastFilteredLogs.map((e) => e.raw || `[${e.time || ''}] [${e.tag || ''}] ${e.message || ''}`).join('\n');
      const blob = new Blob([text || '暂无日志'], { type: 'text/plain;charset=utf-8' });
      const url = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = url;
      a.download = `cloudgrow-logs-${new Date().toISOString().slice(0, 16).replace(/[:T]/g, '-')}.txt`;
      a.click();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
      toast('日志已导出', 'ok');
    });
  }

  document.querySelectorAll('#logFilterChips .chip').forEach((ch) => {
    ch.addEventListener('click', () => {
      document.querySelectorAll('#logFilterChips .chip').forEach((x) => x.classList.remove('active'));
      ch.classList.add('active');
      state.logFilter = ch.dataset.level;
      state.sigs.fullLogs = '';
      loadFullLogs();
    });
  });
  $('logSearchInput').addEventListener('input', () => {
    state.logSearch = $('logSearchInput').value.trim();
    state.sigs.fullLogs = '';
    loadFullLogs();
  });
  $('btnToggleLogScroll').addEventListener('click', () => {
    state.logAutoScroll = !state.logAutoScroll;
    $('btnToggleLogScroll').textContent = `自动滚动：${state.logAutoScroll ? '开' : '关'}`;
  });
  $('btnRefreshLogs').addEventListener('click', () => {
    state.sigs.fullLogs = '';
    loadFullLogs();
  });

  initAuth();
})();
