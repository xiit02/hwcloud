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
    overview: '进度、当前执行与需要处理的事项',
    accounts: '集中管理登录、凭据与 GitCode 绑定',
    pipeline: '查看执行明细与已选任务，重新检查并按需执行单项',
    scheduler: '执行计划决定时间，任务选择决定范围',
    push: '选择推送通道，设置接收方式与通知事件',
    logs: '筛选运行记录，定位异常与执行结果',
  };

  function setTextIfChanged(el, txt) {
    if (el && el.textContent !== txt) el.textContent = txt;
  }

  function switchView(view) {
    closeAllAccountMenus();
    state.view = view;
    setTextIfChanged($('viewTitle'), VIEW_TITLES[view] || '总览仪表盘');
    setTextIfChanged($('viewCrumb'), VIEW_TITLES[view] || '总览仪表盘');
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
    if (view === 'scheduler') {
      loadScheduler();
      syncTaskPolicyAccounts();
      if (taskPolicy.tab === 'tasks' && taskPolicy.accountId && !taskPolicy.loaded && !taskPolicy.busy) loadTaskPolicy();
    }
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
    $('modalBody').classList.remove('account-detail-body');
    $('modalBackdrop').classList.remove('account-drawer-open');
    $('modalDialog').classList.remove('account-drawer', 'modal-wide', 'credentials-dialog', 'gitcode-dialog');
    $('modalTitle').textContent = title;
    $('modalBody').innerHTML = html;
    $('modalBackdrop').classList.remove('hidden');
  }
  function closeModal() {
    $('modalBackdrop').classList.add('hidden');
    $('modalBackdrop').classList.remove('account-drawer-open');
    $('modalDialog').classList.remove('account-drawer', 'modal-wide', 'credentials-dialog', 'gitcode-dialog');
    $('modalBody').classList.remove('account-detail-body');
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

  function updateTopbarClock() {
    const el = $('topbarClock');
    if (!el) return;
    const now = new Date();
    const pad2 = (n) => String(n).padStart(2, '0');
    const txt = `${now.getFullYear()}-${pad2(now.getMonth() + 1)}-${pad2(now.getDate())} ${pad2(now.getHours())}:${pad2(now.getMinutes())}`;
    setTextIfChanged(el, txt);
  }

  function updateCountdown() {
    if (document.hidden) return;
    updateTopbarClock();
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
    const enabledSteps = steps.filter((s) => s.enabled !== false && !s.disabled && s.status !== 'disabled');
    const dTotal = p.daily_total ?? 5;
    const dDone = p.ready ? (p.daily_done ?? 0) : enabledSteps.filter((s) => s.key !== 'blog' && s.done).length;
    const wTotal = p.weekly_total ?? 4;
    const wDone = p.weekly_done ?? 0;
    const mTotal = p.monthly_total ?? 1;
    const mDone = p.monthly_done ?? 0;

    // Overview KPI 3
    setTextIfChanged($('kpiGrowBadge'), `${dDone} / ${dTotal}`);
    const pct = dTotal > 0 ? Math.min(100, Math.round((dDone / dTotal) * 100)) : 0;
    if ($('kpiDailyProgressBar')) $('kpiDailyProgressBar').style.width = pct + '%';
    setTextIfChanged($('kpiDailyPct'), pct + '%');
    const tagEl = $('kpiGrowStateTag');
    if (tagEl) {
      const doneAll = dDone >= dTotal;
      setTextIfChanged(tagEl, dTotal === 0 ? '全部已关闭' : (doneAll ? '全部完成' : (dDone > 0 ? '进行中' : '待执行')));
      const cls = 'badge ' + (dTotal === 0 ? 'badge-muted' : (doneAll ? 'badge-emerald' : (dDone > 0 ? 'badge-cyan' : 'badge-muted')));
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
    const options = accounts.map((a) => [a.id, a.remark || a.username || a.id]);
    const sig = JSON.stringify(options);
    if (state.sigs.logsAcc === sig) return;
    state.sigs.logsAcc = sig;
    const saved = el.value;
    el.replaceChildren(new Option('全部账号', ''), ...options.map(([id, label]) => new Option(label, id)));
    if (options.some(([id]) => id === saved)) el.value = saved;
  }

  function renderOverviewStatus(ov, accounts, activeAcc, runningJob) {
    const badge=$('overviewExecutionBadge');
    badge.textContent=runningJob?'执行中':'空闲';badge.className='badge '+(runningJob?'badge-cyan':'badge-muted');
    $('overviewExecutionTitle').textContent=runningJob?(runningJob.label||runningJob.name):accounts.length?'当前没有正在执行的任务':'添加账号，开始使用';
    $('overviewExecutionDetail').textContent=runningJob?(runningJob.step||'正在运行…'):accounts.length?'按执行计划自动运行，也可前往任务流水线手动执行。':'在「账号与会话」完成登录后，再选择允许执行的任务。';
    const attention=accounts.filter(a=>!a.alive||a.last_error);
    const failed=(ov.pipeline||[]).filter(s=>s.status==='failed'&&!s.disabled&&s.enabled!==false);
    const entries=attention.map(a=>({title:a.remark||a.username||a.id,detail:a.last_error||'会话需要处理，请前往账号页检查'})).concat(failed.map(s=>({title:s.name,detail:s.message||'任务执行未完成，请查看任务明细'})));
    $('overviewAttentionList').innerHTML=entries.length?entries.slice(0,4).map(e=>`<li><span class="event-dot warning"></span><div><strong>${esc(e.title)}</strong><p>${esc(e.detail)}</p></div></li>`).join(''):`<li class="overview-empty-state"><span class="health-check">✓</span><div><strong>${accounts.length?'当前没有待处理事项':'等待添加账号'}</strong><p>${accounts.length?'异常与需人工验证的事项会集中显示在这里。':'添加账号后显示会话和任务状态。'}</p></div></li>`;
    const logs=(ov.logs||[]).slice(-3).reverse();
    $('overviewRecentActivity').innerHTML=logs.length?logs.map(e=>{const tag=normalizeLogTag(e.tag);return `<li class="recent-card-item"><div class="recent-card-top"><time>${esc(e.time||'')}</time><span class="log-tag ${tag.cls}">${esc(tag.label)}</span></div><p>${esc(String(e.message||e.raw||''))}</p></li>`;}).join(''):'<li class="recent-card-item recent-empty"><strong>暂无运行记录</strong><p>任务执行、会话保活与推送记录将实时显示在这里。</p></li>';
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

    // Account Selector (skip rebuild if unchanged or actively focused; hide when no accounts exist)
    const accounts = ov.accounts || [];
    const sel = $('accountSelector');
    sel.classList.toggle('hidden', accounts.length === 0);
    const prevVal = state.selectedAccount;
    const selectorSig = accounts.length
      ? accounts.map((a) => `${a.id}|${a.remark || ''}|${a.username || ''}`).join('\n')
      : '__empty__';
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

    updateTopbarClock();
    const onlineCnt = accounts.filter((a) => a.alive).length;
    const navAccBadge = $('navAccountsBadge');
    if (navAccBadge) {
      navAccBadge.classList.toggle('hidden', accounts.length === 0);
      setTextIfChanged(navAccBadge, `${onlineCnt} 在线`);
    }
    const pushObj = ov.push || {};
    const navPushBadge = $('navPushBadge');
    if (navPushBadge) {
      navPushBadge.classList.toggle('hidden', !(pushObj.configured && pushObj.enabled));
    }
    const topbarStatusText = $('topbarStatusText');
    if (topbarStatusText) {
      setTextIfChanged(
        topbarStatusText,
        runningJob
          ? `执行中 · ${runningJob.label || runningJob.name}`
          : `后台自动巡检中 · 每 ${kaMin} 分钟`
      );
    }
    setTextIfChanged($('kpiOnlineAccounts'), `${onlineCnt} / ${accounts.length}`);
    if ($('pushPreviewAccount')) {
      const accLabel = activeAcc ? (activeAcc.remark || activeAcc.username || activeAcc.id) : '暂未添加账号';
      const pInfo = ov.periodic || {};
      const dDone = pInfo.ready ? (pInfo.daily_done ?? 0) : (ov.pipeline || []).filter((s) => s.enabled !== false && !s.disabled && s.done).length;
      const dTotal = pInfo.daily_total ?? 5;
      setTextIfChanged($('pushPreviewAccount'), accLabel);
      setTextIfChanged($('pushPreviewProgress'), `${dDone} / ${dTotal}（周常 ${pInfo.weekly_done ?? 0}/${pInfo.weekly_total ?? 4}）`);
      const caPts = ov.codearts_points && Number.isFinite(ov.codearts_points.balance) ? ` · 码道 ${ov.codearts_points.balance.toLocaleString()}` : '';
      setTextIfChanged($('pushPreviewPoints'), ov.total_points >= 0 ? `${ov.total_points.toLocaleString()} pt（今日 ${ov.today_delta >= 0 ? '+' : ''}${ov.today_delta || 0}）${caPts}` : '等待同步');
    }

    if (state.view === 'overview') {
      // KPI 1: Points
      setTextIfChanged($('kpiTotalPoints'), ov.total_points >= 0 ? ov.total_points.toLocaleString() : '—');
      const codearts = ov.codearts_points || {};
      setTextIfChanged($('kpiCodeArtsPoints'), Number.isFinite(codearts.balance) ? `码道积分：${codearts.balance.toLocaleString()} · 当前账号` : '码道积分：待查询');
      if ($('kpiCodeArtsPoints')) {
        $('kpiCodeArtsPoints').title = codearts.updated_at ? `活动剩余积分 · 更新于 ${codearts.updated_at}` : '开启码道签到后自动查询，也可点击“刷新积分”';
      }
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
          ssoTxt = `● SSO 正常`;
          ssoCls = 'badge badge-emerald';
        } else if (activeAcc.alive) {
          ssoTxt = '● SSO 待续';
          ssoCls = 'badge badge-amber';
        } else {
          ssoTxt = '● 需重登';
          ssoCls = 'badge badge-red';
        }
        setTextIfChanged(ssoBadge, ssoTxt);
        if (ssoBadge.className !== ssoCls) ssoBadge.className = ssoCls;
        setTextIfChanged($('kpiSsoSub'), sso.updated_at ? `最近触活 ${sso.updated_at} · 每 ${kaMin} 分钟` : `每 ${kaMin} 分钟自动巡检`);


      } else {
        setTextIfChanged($('kpiSsoBadge'), '暂无账号');
        if ($('kpiSsoBadge').className !== 'badge badge-muted') $('kpiSsoBadge').className = 'badge badge-muted';
        setTextIfChanged($('kpiSsoSub'), '添加账号后自动启用保活');

      }

      // KPI 3: Daily & Periodic progress
      renderPeriodicSummaries(ov);

      // KPI 4: Multi-Channel Push
      const push = ov.push || {};
      const pushBadge = $('kpiPushBadge');
      const activeChs = Array.isArray(push.active_channels)
        ? push.active_channels.map((channel) => channel === 'serverchan' ? 'Server酱' : channel)
        : [];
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
        } else if (push.kind === 'serverchan') {
          badgeTxt = 'Server酱 已启用';
        } else if (push.kind === 'webhook') {
          badgeTxt = 'Webhook 已启用';
        }
        setTextIfChanged(pushBadge, activeChs.length > 0 ? activeChs.slice(0, 2).join(' · ') : badgeTxt);
        if (pushBadge.className !== 'badge badge-violet') pushBadge.className = 'badge badge-violet';
        const cnt = activeChs.length || (push.kind === 'both' ? 2 : 1);
        setTextIfChanged($('kpiPushCount'), `${cnt} 通道已启用`);
        const subPrefix = activeChs.length > 0 ? activeChs.join(' · ') : (push.token_masked || '已配置');
        setTextIfChanged($('kpiPushSub'), `${subPrefix} · 战报与掉线告警`);
      } else {
        setTextIfChanged(pushBadge, '未启用');
        if (pushBadge.className !== 'badge badge-muted') pushBadge.className = 'badge badge-muted';
        setTextIfChanged($('kpiPushCount'), '0 通道');
        setTextIfChanged($('kpiPushSub'), '前往「通知推送」配置通道');
      }

      renderOverviewStatus(ov, accounts, activeAcc, runningJob);
      renderTrendChart(ov.trend_7d || []);
    } else if (state.view === 'pipeline') {
      renderPeriodicSummaries(ov);
      renderPipeline(ov.pipeline || [], activeAcc ? activeAcc.id : '', 'fullPipelineList', 'fullPipeline');
    } else if (state.view === 'accounts') {
      renderAccounts(accounts);
    } else if (state.view === 'scheduler') {
      syncTaskPolicyAccounts();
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
      if (btn && !btn.disabled) triggerSingleStep(btn.dataset.id, btn.dataset.step);
    });
  }

  function renderPipeline(steps, accountId, targetId, sigKey) {
    bindPipelineClicks(targetId);
    const sig = JSON.stringify([accountId, steps]);
    if (state.sigs[sigKey] === sig) return;
    state.sigs[sigKey] = sig;

    const html = steps.map((st, idx) => {
      const disabled = st.enabled === false || !!st.disabled || st.status === 'disabled';
      const message = disabled ? '已关闭 · 自动巡航会跳过' : (st.message || '');
      const isSyncing = !disabled && st.done && String(message).includes('同步');
      const iconCls = disabled ? 'disabled' : (isSyncing ? 'syncing' : (st.done ? 'done' : (st.status === 'failed' ? 'failed' : 'pending')));
      const iconChar = disabled ? '—' : (isSyncing ? '⏳' : (st.done ? '✓' : (st.status === 'failed' ? '!' : (idx + 1))));
      const canRerun = !disabled && st.key !== 'blog' && !!accountId;
      return `
        <div class="step-row">
          <div class="step-left">
            <span class="step-icon ${iconCls}">${iconChar}</span>
            <div style="min-width:0">
              <div class="step-title">${esc(st.name)} <span class="muted-text">· ${esc(st.mode)}</span></div>
              <div class="step-msg" title="${esc(message)}">${esc(message)}</div>
            </div>
          </div>
          <div class="step-right">
            <span class="reward-tag">${esc(st.reward)}</span>
            ${canRerun ? `<button class="btn btn-secondary btn-sm" data-step="${esc(st.key)}" data-id="${esc(accountId)}" title="重新检查任务状态；未完成时执行，已完成项不会强制重跑">重新检查/执行</button>` : ''}
          </div>
        </div>
      `;
    }).join('');
    $(targetId).innerHTML = html;
  }

  function renderPointsSparkline(series) {
    const spark = $('kpiPointsSpark');
    if (!spark) return;
    const vals = series.length >= 2 ? series.map((p) => p.points) : [18, 22, 20, 27, 25, 31, 34];
    const isDemo = series.length < 2;
    const minV = Math.min(...vals), maxV = Math.max(...vals);
    const w = 180, h = 28, padX = 2, padY = 4;
    const pts = vals.map((v, i) => {
      const x = padX + (i / (vals.length - 1)) * (w - padX * 2);
      const r = maxV === minV ? 0.5 : (v - minV) / (maxV - minV);
      const y = padY + (h - padY * 2) * (1 - r);
      return { x, y };
    });
    let d = `M${pts[0].x.toFixed(1)},${pts[0].y.toFixed(1)}`;
    for (let i = 0; i < pts.length - 1; i++) {
      const cx = ((pts[i].x + pts[i + 1].x) / 2).toFixed(1);
      d += ` Q${pts[i].x.toFixed(1)},${pts[i].y.toFixed(1)} ${cx},${((pts[i].y + pts[i + 1].y) / 2).toFixed(1)}`;
    }
    const last = pts[pts.length - 1];
    d += ` T${last.x.toFixed(1)},${last.y.toFixed(1)}`;
    const area = `${d} L${last.x.toFixed(1)},${h} L${pts[0].x.toFixed(1)},${h} Z`;
    spark.innerHTML = `<svg viewBox="0 0 ${w} ${h}" preserveAspectRatio="none" style="opacity:${isDemo ? '0.35' : '1'}"><defs><linearGradient id="spFill" x1="0" y1="0" x2="0" y2="1"><stop offset="0%" stop-color="#3fb984" stop-opacity="0.20"/><stop offset="100%" stop-color="#3fb984" stop-opacity="0"/></linearGradient></defs><path d="${area}" fill="url(#spFill)"/><path d="${d}" fill="none" stroke="#3fb984" stroke-width="1.6" stroke-linecap="round"/></svg>`;
  }

  let trendResizeBound = false;
  function renderTrendChart(series) {
    renderPointsSparkline(series || []);
    const box = $('trendChartBox');
    if (!box) return;
    if (!trendResizeBound && typeof ResizeObserver !== 'undefined') {
      trendResizeBound = true;
      let rafId = 0;
      new ResizeObserver(() => {
        if (rafId) cancelAnimationFrame(rafId);
        rafId = requestAnimationFrame(() => {
          if (state.view === 'overview' && state.overview) {
            renderTrendChart(state.overview.trend_7d || []);
          }
        });
      }).observe(box);
    }
    const boxW = Math.round(box.clientWidth || 0);
    const w = Math.max(340, boxW || 600);
    const h = 216;
    const sig = JSON.stringify([series, w]);
    if (state.sigs.trend === sig) return;
    state.sigs.trend = sig;
    const statsEl = $('trendSummaryStats');
    if (!series.length) {
      if (statsEl) setTextIfChanged(statsEl, '');
      box.innerHTML = `<div class="trend-empty-state"><svg viewBox="0 0 ${w} 140" preserveAspectRatio="xMidYMid meet"><line x1="24" y1="26" x2="${w - 24}" y2="26" stroke="rgba(148,163,184,0.10)" stroke-dasharray="4,5"/><line x1="24" y1="68" x2="${w - 24}" y2="68" stroke="rgba(148,163,184,0.10)" stroke-dasharray="4,5"/><line x1="24" y1="110" x2="${w - 24}" y2="110" stroke="rgba(148,163,184,0.10)" stroke-dasharray="4,5"/><path d="M28,104 C${Math.round(w*0.25)},92 ${Math.round(w*0.45)},76 ${Math.round(w*0.62)},82 C${Math.round(w*0.78)},88 ${Math.round(w*0.88)},52 ${w-28},42" fill="none" stroke="rgba(56,189,248,0.22)" stroke-width="2" stroke-dasharray="5,5"/></svg><p>添加账号并同步积分后，这里将展示近 7 日成长趋势曲线</p></div>`;
      return;
    }
    const vals = series.map((p) => p.points);
    const minVal = Math.min(...vals);
    const maxVal = Math.max(...vals);
    const avgVal = Math.round(vals.reduce((a, b) => a + b, 0) / vals.length);
    const delta7 = vals.length >= 2 ? vals[vals.length - 1] - vals[0] : 0;
    if (statsEl) {
      setTextIfChanged(statsEl, `7日变化 ${delta7 >= 0 ? '+' : ''}${delta7.toLocaleString()} · 均值 ${avgVal.toLocaleString()}`);
    }
    const pad = Math.max(20, Math.round((maxVal - minVal) * 0.32));
    const lo = Math.max(0, minVal - pad);
    const hi = maxVal + pad;
    const padX = 36, padTop = 32, padBottom = 30, plotW = w - padX * 2, plotH = h - padTop - padBottom;

    const pts = series.map((p, i) => {
      const x = padX + (series.length === 1 ? plotW / 2 : (i / (series.length - 1)) * plotW);
      const ratio = hi === lo ? 0.5 : (p.points - lo) / (hi - lo);
      const y = padTop + plotH - ratio * plotH;
      return { ...p, x, y };
    });

    let linePath = `M${pts[0].x.toFixed(1)},${pts[0].y.toFixed(1)}`;
    if (pts.length === 2) {
      linePath += ` L${pts[1].x.toFixed(1)},${pts[1].y.toFixed(1)}`;
    } else if (pts.length > 2) {
      for (let i = 0; i < pts.length - 1; i++) {
        const p0 = pts[Math.max(0, i - 1)];
        const p1 = pts[i];
        const p2 = pts[i + 1];
        const p3 = pts[Math.min(pts.length - 1, i + 2)];
        const cp1x = p1.x + (p2.x - p0.x) / 6;
        const cp1y = Math.min(padTop + plotH, Math.max(padTop, p1.y + (p2.y - p0.y) / 6));
        const cp2x = p2.x - (p3.x - p1.x) / 6;
        const cp2y = Math.min(padTop + plotH, Math.max(padTop, p2.y - (p3.y - p1.y) / 6));
        linePath += ` C${cp1x.toFixed(1)},${cp1y.toFixed(1)} ${cp2x.toFixed(1)},${cp2y.toFixed(1)} ${p2.x.toFixed(1)},${p2.y.toFixed(1)}`;
      }
    }
    const baseY = (padTop + plotH).toFixed(1);
    const areaPath = `${linePath} L${pts[pts.length - 1].x.toFixed(1)},${baseY} L${pts[0].x.toFixed(1)},${baseY} Z`;
    const gridYs = [0, 0.33, 0.66, 1].map((r) => (padTop + plotH * r).toFixed(1));
    const avgRatio = hi === lo ? 0.5 : (avgVal - lo) / (hi - lo);
    const avgY = (padTop + plotH - avgRatio * plotH).toFixed(1);
    const showAllVals = pts.length <= 7 && w >= 420;

    box.innerHTML = `
      <svg viewBox="0 0 ${w} ${h}" preserveAspectRatio="xMidYMid meet">
        <defs>
          <linearGradient id="cgArea" x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stop-color="#58a6ff" stop-opacity="0.16"/>
            <stop offset="100%" stop-color="#58a6ff" stop-opacity="0.0"/>
          </linearGradient>
          <linearGradient id="cgStroke" x1="0" y1="0" x2="1" y2="0">
            <stop offset="0%" stop-color="#58a6ff"/>
            <stop offset="100%" stop-color="#3fb984"/>
          </linearGradient>
        </defs>
        ${gridYs.map((y) => `<line x1="${padX}" y1="${y}" x2="${w - padX}" y2="${y}" stroke="rgba(255,255,255,0.06)" stroke-dasharray="3,4"></line>`).join('')}
        <line x1="${padX}" y1="${avgY}" x2="${w - padX}" y2="${avgY}" stroke="rgba(148,163,184,0.20)" stroke-dasharray="4,4"></line>
        <path d="${areaPath}" fill="url(#cgArea)"></path>
        <path d="${linePath}" fill="none" stroke="url(#cgStroke)" stroke-width="2.1" stroke-linecap="round" stroke-linejoin="round"></path>
        ${pts.map((p, idx) => {
          const isLast = idx === pts.length - 1;
          const lx = Math.min(w - 28, Math.max(28, p.x));
          const valY = Math.max(16, p.y - 12);
          return `
            <circle cx="${p.x.toFixed(1)}" cy="${p.y.toFixed(1)}" r="${isLast ? 4.4 : 3.5}" fill="#151922" stroke="${isLast ? '#3fb984' : '#58a6ff'}" stroke-width="2">
              <title>${esc(p.date)}: ${p.points.toLocaleString()} 积分</title>
            </circle>
            ${(showAllVals || isLast) ? `<text x="${lx.toFixed(1)}" y="${valY.toFixed(1)}" fill="${isLast ? '#e2e8f0' : '#8b95a7'}" font-size="${isLast ? '12' : '11'}" font-weight="${isLast ? '600' : '500'}" text-anchor="middle">${p.points.toLocaleString()}</text>` : ''}
            <text x="${p.x.toFixed(1)}" y="${h - 6}" fill="${isLast ? '#c4cddb' : '#6b7280'}" font-size="11" text-anchor="middle">${esc(p.label)}</text>
          `;
        }).join('')}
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
      case 'codearts':
      case '码道':
        return { label: '码道', cls: 'tag-codearts' };
      case '定时':
      case 'scheduler-v2':
        return { label: '定时', cls: 'tag-sched' };
      case '推送':
      case 'push':
      case 'bark':
      case 'pushplus':
      case 'serverchan':
      case 'server酱':
      case 'webhook':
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

  function closeAllAccountMenus(exceptEl = null) {
    document.querySelectorAll('details.account-more[open]').forEach((d) => {
      if (d !== exceptEl) d.removeAttribute('open');
    });
  }

  let accountMenusGlobalBound = false;
  function bindAccountsGridEvents() {
    if (!accountMenusGlobalBound) {
      accountMenusGlobalBound = true;
      document.addEventListener('click', (e) => {
        const inside = e.target.closest('details.account-more');
        closeAllAccountMenus(inside);
      });
      document.addEventListener('keydown', (e) => {
        if (e.key === 'Escape') {
          closeAllAccountMenus();
          if ($('modalBackdrop') && !$('modalBackdrop').classList.contains('hidden')) closeModal();
        }
      });
    }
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
      if (e.target.closest('.account-menu button')) closeAllAccountMenus();
      if(e.target.closest('[data-nav-add-account]')) return openAddAccountModal();
      const detail=e.target.closest('[data-acc-detail]');
      if(detail){const a=(state.overview?.accounts||[]).find(a=>a.id===detail.dataset.accDetail);if(a)openAccountDetails(a);return;}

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
  function accountBindingLabel(a) {
    const labels={bound:'三站已绑定',partial:'部分绑定',unbound:'未绑定',mismatch:'绑定不一致',error:'查询失败'};
    return labels[a.gitcode_bind_state] || (a.gitcode_user?'待核验':'未配置');
  }
  function accountSessionBadge(a) {
    return a.alive ? `<span class="badge ${a.sso?.sso_alive?'badge-emerald':'badge-amber'}">${a.sso?.sso_alive?'会话在线':'成长中心在线'}</span>` : '<span class="badge badge-red">需要登录</span>';
  }
  function renderAccounts(accounts) {
    bindAccountsGridEvents();
    const query=($('accountSearch')?.value||'').trim().toLowerCase();
    const sig=JSON.stringify([accounts,query]);if(state.sigs.accounts===sig)return;state.sigs.accounts=sig;
    const list=accounts.filter(a=>[a.id,a.remark,a.username].some(v=>String(v||'').toLowerCase().includes(query)));
    setTextIfChanged($('accountsCount'),`${accounts.length} 个账号 · ${accounts.filter(a=>a.alive).length} 个在线`);
    const grid=$('accountsGrid');
    if(!accounts.length){grid.innerHTML='<div class="card account-empty"><h3>添加你的第一个账号</h3><p class="card-sub">登录后会独立保存会话，再按需要选择任务。</p><button type="button" class="btn btn-primary" data-nav-add-account>添加华为云账号</button></div>';return;}
    if(!list.length){grid.innerHTML='<div class="card account-empty">没有匹配的账号，请调整搜索条件。</div>';return;}
    grid.innerHTML=`<div class="account-table"><div class="account-table-head"><span>账号</span><span>会话</span><span>积分</span><span>GitCode</span><span>自动保活</span><span>操作</span></div>${list.map(a=>{
      const title=a.remark||a.username||a.id;
      return `<article class="account-table-row"><div class="account-identity"><span class="account-avatar" aria-hidden="true">${esc([...title][0]||'账')}</span><div><strong>${esc(title)}</strong><small>${esc(a.id)}${a.username&&a.username!==a.id&&a.username!==title?' · '+esc(a.username):''}</small></div></div><div class="account-cell" data-label="会话">${accountSessionBadge(a)}</div><div class="account-cell account-points" data-label="积分">${a.beans>=0?Number(a.beans).toLocaleString():'—'}</div><div class="account-cell" data-label="GitCode"><span class="${a.gitcode_bind_state==='bound'?'binding-good':''}">${esc(accountBindingLabel(a))}</span></div><div class="account-cell" data-label="自动保活"><label class="switch-toggle"><input aria-label="${esc(title)}自动保活" type="checkbox" data-ka-toggle="${esc(a.id)}" ${a.auto_keep_alive?'checked':''}><span class="switch-slider"></span></label></div><div class="account-row-actions"><button type="button" class="btn btn-secondary btn-sm" data-acc-detail="${esc(a.id)}">管理</button><button type="button" class="btn btn-secondary btn-sm" data-acc-gitcode="${esc(a.id)}">GitCode</button><details class="account-more"><summary class="btn btn-ghost btn-sm" aria-label="${esc(title)}更多操作">⋯</summary><div class="account-menu"><button type="button" data-acc-login="${esc(a.id)}">重新登录</button><button type="button" data-acc-ka="${esc(a.id)}">立即保活</button><button type="button" data-acc-pwd="${esc(a.id)}">登录凭据</button><button type="button" data-acc-remark="${esc(a.id)}" data-cur="${esc(a.remark||'')}">编辑备注</button><button type="button" class="danger-text" data-acc-del="${esc(a.id)}">删除账号</button></div></details></div></article>`;
    }).join('')}</div><p class="account-list-hint">选择“管理”查看会话详情与凭据；任务开关在定时巡航中独立设置。</p>`;
  }
  function openAccountDetails(a) {
    const title=a.remark||a.username||a.id;
    openModal('账号详情',`<section class="account-detail"><header class="account-detail-header"><span class="account-avatar large" aria-hidden="true">${esc([...title][0]||'账')}</span><div><h3>${esc(title)}</h3><p>${esc(a.id)}</p></div>${accountSessionBadge(a)}</header><div class="account-detail-summary"><div class="account-points-card"><span>当前积分</span><strong>${a.beans>=0?Number(a.beans).toLocaleString():'—'}</strong></div><div class="account-binding-card"><span>GitCode 绑定</span><strong class="${a.gitcode_bind_state==='bound'?'binding-good':''}">${esc(accountBindingLabel(a))}</strong><button type="button" id="detailGitCode" class="btn-link">管理绑定 →</button></div></div><h4>会话与任务</h4><dl class="account-detail-meta"><div><dt>上次检查</dt><dd>${esc(a.last_check||'尚未检查')}</dd></div><div><dt>SSO 触活</dt><dd>${esc(a.sso?.updated_at||'等待巡检')}</dd></div><div><dt>任务配置</dt><dd><button type="button" id="detailTaskConfig" class="btn-link">查看任务选择 →</button></dd></div></dl><label class="account-detail-keepalive"><span><strong>后台自动保活</strong><small>按设置的间隔维护当前账号会话</small></span><span class="switch-toggle"><input id="detailKeepalive" type="checkbox" ${a.auto_keep_alive?'checked':''}><span class="switch-slider"></span></span></label><h4>账号操作</h4><div class="account-detail-actions"><button type="button" id="detailLogin" class="btn btn-primary">重新登录</button><button type="button" id="detailKeepaliveNow" class="btn btn-secondary">立即保活</button><button type="button" id="detailCredentials" class="btn btn-secondary">管理登录凭据</button></div><p class="account-detail-note">登录与绑定相互独立，凭据仅保存在本地。</p></section>`);
    $('modalBody').classList.add('account-detail-body');
    $('modalBackdrop').classList.add('account-drawer-open');
    $('modalDialog').classList.add('account-drawer');
    $('detailLogin').onclick=()=>{closeModal();startChromeManualLogin(a.id,false);};
    $('detailGitCode').onclick=()=>{closeModal();openGitCodeModal(a);};
    $('detailKeepaliveNow').onclick=()=>triggerKeepAlive(a.id);
    $('detailCredentials').onclick=()=>{closeModal();openSavePasswordModal(a);};
    $('detailTaskConfig').onclick=()=>{closeModal();switchView('scheduler');taskPolicy.accountId=a.id;taskPolicy.loaded=false;setSchedulerTab('tasks');};
    $('detailKeepalive').onchange=async e=>{const el=e.target,value=el.checked;el.disabled=true;try{const res=await api('/api/accounts/autokeepalive',{method:'POST',body:JSON.stringify({id:a.id,enabled:value})});if(res.error)throw Error(res.error);a.auto_keep_alive=value;state.sigs.accounts='';await refreshOverview();}catch(err){el.checked=!value;toast('更新失败：'+err.message,'err');}finally{el.disabled=false;}};
  }

  // ===== Actions & Modals =====
  $('accountSearch').addEventListener('input',()=>renderAccounts(state.overview?.accounts||[]));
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
    if (id === 'all' && state.overview && Array.isArray(state.overview.accounts) && state.overview.accounts.length === 0) {
      toast('暂无华为云账号，请先在「账号与会话」添加账号并登录', 'err');
      return;
    }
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

  $('btnOpenAddAccount').addEventListener('click', openAddAccountModal);

  function openAddAccountModal() {
    openModal('添加华为云账号', `
      <div class="inline-alert info">同一手机号关联多个华为云账号时，请填写唯一华为登录名，账号会分开保存会话。</div>
      <div class="field">
        <label>手机号</label>
        <input id="addPhoneInput" placeholder="例如：13800138000">
      </div>
      <div class="field">
        <label>华为云登录名 / 用户名 / 邮箱</label>
        <input id="addLoginAccountInput" placeholder="用于区分同手机号下的华为云账号">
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
      const phone = $('addPhoneInput').value.trim();
      const loginAccount = $('addLoginAccountInput').value.trim();
      const pwd = $('addPwdInput').value;
      startChromeManualLogin('', true, pwd, loginAccount, phone);
    };
  }

  async function startChromeManualLogin(id, autoDetect, password = '', loginAccount = '', phone = '') {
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
      if (loginAccount) body.login_account = loginAccount;
      if (phone) body.phone = phone;
      const res = await api('/api/accounts/manual-login', {
        method: 'POST',
        body: JSON.stringify(body),
        timeoutMs: 30 * 60 * 1000,
      });
      if (!res.ok) throw new Error(res.error || '未完成登录');
      if (res.id) state.selectedAccount = res.id;
      closeModal();
      toast(`✅ 登录成功：${res.username || res.id}`, 'ok');
      state.sigs.accounts = '';
      await refreshOverview();
    } catch (e) {
      const msgEl = $('chromeLoginMsg');
      if (msgEl) {
        msgEl.className = 'inline-alert error';
        msgEl.textContent = '登录失败：' + e.message;
      }
      toast('登录失败：' + e.message, 'err');
    }
  }

  function openSavePasswordModal(accOrId) {
    const acc = typeof accOrId === 'string' ? { id: accOrId } : (accOrId || {});
    const id = acc.id || '';
    const loginDefault = acc.login_account || acc.phone || acc.username || id;
    openModal('保存华为云登录凭据', `
      <section class="credentials-modal">
        <div class="credentials-notice">
          <span class="credentials-notice-icon" aria-hidden="true"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6"><rect x="5" y="10" width="14" height="11" rx="2"/><path d="M8 10V7a4 4 0 0 1 8 0v3M12 14v3"/></svg></span>
          <div><strong>本地凭据自动登录</strong><p>会话过期时，后台会尝试使用本机保存的凭据重新登录。</p><small>只有触发短信、滑块或密码错误时，才会推送手机告警。</small><em>仅保存在本机</em></div>
          <aside><small>安全说明</small><strong>密码不会展示</strong><span>验证成功后才保存</span></aside>
        </div>
        <div class="field"><label for="saveLoginAccountVal">登录账号 <span class="credentials-account-hint">手机号 / 华为账号名 / 邮箱</span></label><input id="saveLoginAccountVal" value="${esc(loginDefault)}" placeholder="例如：13800138000 或 hw_0086..."></div>
        <div class="field"><label for="savePwdVal">华为云登录密码</label><input id="savePwdVal" type="password" placeholder="输入密码（仅存在本机）"></div>
        <div class="btn-group credentials-modal-actions"><button id="savePwdCancel" class="btn btn-ghost">取消</button><button id="savePwdSubmit" class="btn btn-primary">保存凭据</button></div>
      </section>
    `);
    $('modalDialog').classList.add('credentials-dialog');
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
      <section class="remark-modal">
        <div class="remark-account"><span class="remark-account-avatar" aria-hidden="true">${esc([...id][0]||'账')}</span><div><strong>${esc(id)}</strong><small>华为云账号备注</small></div></div>
        <div class="field remark-field">
          <label for="remarkInput">备注名称</label>
          <input id="remarkInput" value="${esc(cur)}" placeholder="例如：主号 / 云电脑挂机">
        </div>
        <p class="remark-help">设置便于识别的名称，仅显示在本地账号列表中。</p>
        <div class="btn-group remark-actions">
          <button id="remarkSave" class="btn btn-primary">保存备注</button>
        </div>
      </section>
    `);
    $('remarkSave').onclick = async () => {
      const r = await api('/api/accounts/remark', { method: 'POST', body: JSON.stringify({ id, remark: $('remarkInput').value }) });
      if (r.error) return toast(r.error, 'err');
      toast('备注已更新', 'ok');
      closeModal();
      refreshOverview();
    };
  }

  function renderBindBanner(st, msg, uname, detail) {
    let tone = 'info', icon = 'i';
    let heading = msg || '点击「刷新状态」可实时核对三处实践中心绑定';
    let description = '';
    if (st === 'bound') {
      tone = 'ok'; icon = '✓';
      heading = msg || `三处实践中心均已绑定（${uname || '已关联'}）`;
    } else if (st === 'partial') {
      tone = 'warn'; icon = '!';
      heading = msg || '部分实践中心未绑定，请按下方按钮补齐 OAuth 授权';
    } else if (st === 'unbound') {
      tone = 'warn'; icon = '!';
      heading = 'GitCode 尚未绑定到华为云';
      description = msg
        ? `${msg}；请分别完成下方三站 OAuth 授权。`
        : '请分别完成下方三站 OAuth 授权，否则 Issue / Star 不会计入成长中心。';
    } else if (st === 'mismatch' || st === 'error') {
      tone = 'error'; icon = '!';
      heading = msg || '绑定状态异常';
    }
    let banner = `<div class="inline-alert ${tone} gitcode-bind-summary" id="gcBindBanner"><span class="gitcode-summary-icon" aria-hidden="true">${icon}</span><div><strong>${esc(heading)}</strong>${description ? `<p>${esc(description)}</p>` : ''}</div></div>`;
    detail = detail || {};
    const renderSiteRow = (label, taskName, checking, bound, user, err, busyMap) => {
      const knownUnbound = bound === false || st === 'unbound';
      let badge = knownUnbound ? '<span class="badge badge-amber">未绑定</span>' : '<span class="badge badge-muted">待核对</span>';
      let btnHtml = knownUnbound
        ? `<button type="button" class="btn btn-secondary btn-xs" data-site-bind="${taskName}" aria-label="${label} OAuth 绑定">OAuth 绑定</button>`
        : '<button type="button" class="btn btn-secondary btn-xs" data-site-retry>核对状态</button>';
      if (busyMap && busyMap[taskName]) {
        btnHtml = `<button type="button" class="btn btn-secondary btn-xs" data-site-bind="${taskName}" disabled>授权中…</button>`;
      }
      if (checking) {
        badge = '<span class="badge badge-muted">核对中…</span>';
        if (!(busyMap && busyMap[taskName])) {
          btnHtml = `<button type="button" class="btn btn-secondary btn-xs" data-site-bind="${taskName}" disabled>查询中…</button>`;
        }
      } else if (err) {
        badge = `<span class="badge badge-red" title="${esc(err)}">查询失败</span>`;
        if (!(busyMap && busyMap[taskName])) {
          btnHtml = '<button type="button" class="btn btn-secondary btn-xs" data-site-retry>重试查询</button>';
        }
      } else if (bound) {
        badge = `<span class="badge badge-emerald">已绑定${user ? ' · ' + esc(user) : ''}</span>`;
        btnHtml = '<span class="bind-done-tag">已生效</span>';
      }
      return `
        <div class="bind-site-row">
          <div class="bind-site-heading"><span class="bind-site-icon" aria-hidden="true">${{ bindgitcode: 'A', 'aidev-bind': 'AI', 'harmony-bind': 'H' }[taskName]}</span><span class="bind-site-name">${label}</span></div>
          <div class="bind-site-actions">${badge}${btnHtml}</div>
        </div>
      `;
    };
    const busyMap = detail._busy || null;
    banner += `
      <div class="bind-status-list">
        ${renderSiteRow('Agent 实践中心', 'bindgitcode', !!detail.hoh_checking, detail.hoh_bound, detail.hoh_user, detail.hoh_err, busyMap)}
        ${renderSiteRow('AI 云原生实践中心', 'aidev-bind', !!detail.aidev_checking, detail.aidev_bound, detail.aidev_user, detail.aidev_err, busyMap)}
        ${renderSiteRow('鸿蒙实践中心', 'harmony-bind', !!detail.harmony_checking, detail.harmony_bound, detail.harmony_user, detail.harmony_err, busyMap)}
      </div>
    `;
    return banner;
  }

  function openGitCodeModal(acc) {
    const plat = (state.overview && state.overview.app && state.overview.app.platform) || '';
    const isLinux = plat.startsWith('linux/');
    const vncBtn = isLinux
      ? '<a class="btn btn-secondary btn-sm" href="/vnc/" target="_blank" rel="noopener">打开远程桌面 (noVNC)</a>'
      : '';
    state.gcDetailCache = state.gcDetailCache || {};
    const liveDetail = Object.assign(
      { hoh_checking: false, aidev_checking: false, harmony_checking: false, _busy: {} },
      acc.gitcode_bind_detail || state.gcDetailCache[acc.id] || (acc.gitcode_user ? { hoh_checking: true, aidev_checking: true, harmony_checking: true } : {})
    );
    const hasRows = !!acc.gitcode_user || !!acc.gitcode_bind_detail || !!state.gcDetailCache[acc.id];
    openModal('GitCode 账号与三站 OAuth 绑定', `
      <section class="gitcode-modal">
        <div class="gitcode-intro">查看实践中心授权状态，并管理用于自动登录的 GitCode 凭据。</div>
        <div class="gitcode-bind-heading"><h4>实践中心</h4><button type="button" id="gcCheckBindBtn" class="btn btn-secondary btn-sm">刷新状态</button></div>
        <div id="gcBindBox" class="gitcode-bind-box">${renderBindBanner(acc.gitcode_bind_state, acc.gitcode_bind_msg, acc.gitcode_user, hasRows ? liveDetail : null)}</div>
        <p class="gitcode-independent-note">华为云绑定状态与本机 GitCode 登录相互独立。</p>
        <div class="gitcode-credentials">
          <div class="gitcode-section-heading"><h4>GitCode 登录凭据</h4><p>验证成功后才会保存；密码留空可保留已保存凭据。</p></div>
          <div class="form-2col">
            <div class="field-compact"><label for="gcUserInput">用户名</label><input id="gcUserInput" value="${esc(acc.gitcode_user || '')}" placeholder="输入 GitCode 用户名"></div>
            <div class="field-compact"><label for="gcPassInput">密码</label><input id="gcPassInput" type="password" placeholder="${acc.gitcode_pass_saved ? '已保存密码，留空保持不变' : '输入 GitCode 密码'}"></div>
          </div>
          <div id="gcActionMsg" class="inline-alert info hidden"></div>
          <p class="gitcode-security-note">登录验证失败时，本次输入不会保存。</p>
        </div>
        <div class="gitcode-modal-actions">
          ${vncBtn}
          <button type="button" id="gcCloseBtn" class="btn btn-ghost">关闭</button>
          <button type="button" id="gcSaveLoginBtn" class="btn btn-primary">验证并保存 GitCode</button>
        </div>
      </section>
    `);

    const modalCard = $('modalBody').closest('.modal-card');
    if (modalCard) modalCard.classList.add('gitcode-dialog');
    $('modalCloseBtn').addEventListener('click', () => modalCard && modalCard.classList.remove('gitcode-dialog'), { once: true });

    const closeAll = () => {
      if (modalCard) modalCard.classList.remove('gitcode-dialog');
      closeModal();
    };
    $('gcCloseBtn').onclick = closeAll;

    let lastBindSuccess = null;
    let bindRefreshBusy = false;
    let bindRefreshVersion = 0;
    let credentialsBusy = false;
    const showCredentialFailure = (error) => {
      const reason = error.message || '未能确认登录成功';
      const message = `本次 GitCode 登录验证失败：${reason}，输入未保存；华为云三站绑定关系仍存在，但不代表 GitCode 当前可正常登录。`;
      const msgEl = $('gcActionMsg');
      if (msgEl) {
        msgEl.className = 'inline-alert error';
        msgEl.textContent = '❗ ' + message;
      }
      toast(message, 'err');
      if (/密码错误|用户名或密码/.test(error.message || '') && $('gcPassInput')) {
        $('gcPassInput').value = '';
        $('gcPassInput').placeholder = '验证失败，密码未保存，请重新输入';
        $('gcPassInput').classList.add('input-error');
        $('gcPassInput').focus();
        $('gcPassInput').oninput = () => $('gcPassInput').classList.remove('input-error');
      }
    };
    const verifyAndSaveGitCode = async (user, password) => {
      if (credentialsBusy) throw new Error('正在验证并保存 GitCode，请稍候');
      credentialsBusy = true;
      const saveBtn = $('gcSaveLoginBtn');
      if (saveBtn) {
        saveBtn.disabled = true;
        saveBtn.textContent = '正在验证并保存 GitCode…';
      }
      try {
        const res = await api('/api/accounts/gitcode', {
          method: 'POST', timeoutMs: 240000,
          body: JSON.stringify({ id: acc.id, user, password }),
        });
        if (res.error || res.ok !== true || res.credentials_verified !== true) {
          throw new Error(res.error || '服务端尚未确认 GitCode 登录验证成功');
        }
        const realUser = res.gitcode_username || user;
        const usernameChanged = realUser !== acc.gitcode_user;
        acc.gitcode_user = realUser;
        acc.gitcode_pass_saved = true;
        // Any in-flight check belongs to the previous credential snapshot.
        ++bindRefreshVersion;
        bindRefreshBusy = false;
        if (usernameChanged) {
          acc.gitcode_bind_state = '';
          acc.gitcode_bind_msg = '';
          acc.gitcode_bind_detail = null;
          delete state.gcDetailCache[acc.id];
          ['hoh', 'aidev', 'harmony'].forEach((site) => {
            delete liveDetail[`${site}_bound`];
            liveDetail[`${site}_user`] = '';
            liveDetail[`${site}_err`] = '';
            liveDetail[`${site}_checking`] = true;
          });
        }
        if ($('gcUserInput')) $('gcUserInput').value = realUser;
        if ($('gcPassInput')) {
          $('gcPassInput').value = '';
          $('gcPassInput').placeholder = '密码已验证并保存，留空保持不变';
          $('gcPassInput').classList.remove('input-error');
        }
        return { ...res, gitcode_username: realUser };
      } finally {
        credentialsBusy = false;
        if ($('gcSaveLoginBtn')) {
          $('gcSaveLoginBtn').disabled = false;
          $('gcSaveLoginBtn').textContent = '验证并保存 GitCode';
        }
      }
    };
    const bindSiteEvents = () => {
      document.querySelectorAll('#gcBindBox [data-site-retry]').forEach((btn) => {
        btn.disabled = bindRefreshBusy;
        btn.onclick = () => refreshBindState();
      });
      document.querySelectorAll('#gcBindBox [data-site-bind]').forEach((btn) => {
        btn.onclick = async () => {
          if (credentialsBusy) return toast('正在验证并保存 GitCode，请稍候', 'err');
          const taskName = btn.dataset.siteBind;
          lastBindSuccess = null;
          const user = $('gcUserInput').value.trim();
          const password = $('gcPassInput').value;
          let verifyingCredentials = user !== (acc.gitcode_user || '') || password !== '' || !acc.gitcode_pass_saved;
          liveDetail._busy[taskName] = true;
          btn.disabled = true;
          btn.textContent = '授权中…';
          const msgEl = $('gcActionMsg');
          msgEl.className = 'inline-alert info';
          msgEl.textContent = isLinux
            ? '正在执行 GitCode OAuth 授权绑定（如长时间未完成，可点下方「打开远程桌面 noVNC」查看确认）…'
            : '正在通过浏览器完成 GitCode OAuth 授权绑定，请稍候…';
          msgEl.classList.remove('hidden');
          try {
            if (verifyingCredentials) {
              msgEl.textContent = '正在验证并保存 GitCode，验证成功后继续 OAuth 授权…';
              await verifyAndSaveGitCode(user, password);
              verifyingCredentials = false;
              msgEl.textContent = 'GitCode 已验证并保存，正在继续 OAuth 授权…';
            }
            const res = await api(`/api/accounts/run?id=${encodeURIComponent(acc.id)}&name=${encodeURIComponent(taskName)}`, {
              method: 'POST', timeoutMs: 300000,
            });
            if (res.error || res.ok === false) throw new Error(res.error || res.msg || 'OAuth 绑定未完成');
            delete liveDetail._busy[taskName];
            msgEl.className = 'inline-alert ok';
            const siteKey = { bindgitcode: 'hoh', 'aidev-bind': 'aidev', 'harmony-bind': 'harmony' }[taskName];
            lastBindSuccess = { siteKey, msg: res.msg || 'OAuth 绑定成功' };
            msgEl.textContent = `✅ ${lastBindSuccess.msg}`;
            toast(lastBindSuccess.msg, 'ok');
            await refreshBindState();
          } catch (e) {
            delete liveDetail._busy[taskName];
            btn.disabled = false;
            btn.textContent = 'OAuth 绑定';
            if (verifyingCredentials) {
              showCredentialFailure(e);
            } else {
              msgEl.className = 'inline-alert error';
              msgEl.textContent = '❗ ' + e.message;
              toast('绑定失败：' + e.message, 'err');
            }
          }
        };
      });
    };
    bindSiteEvents();

    const refreshBindState = async () => {
      const box = $('gcBindBox');
      const btn = $('gcCheckBindBtn');
      if (!box || bindRefreshBusy || credentialsBusy) return;
      bindRefreshBusy = true;
      const requestVersion = ++bindRefreshVersion;
      const origBtnText = btn ? btn.textContent : '';
      if (btn) {
        btn.disabled = true;
        btn.textContent = '并发核对中…';
      }
      // Binding queries use saved credentials, never an unverified username typed in the form.
      const userNow = acc.gitcode_user || '';
      if (!userNow) {
        try {
          const res = await api(`/api/accounts/gitcode/bindstate?id=${encodeURIComponent(acc.id)}`, { timeoutMs: 95000 });
          if (requestVersion === bindRefreshVersion && $('gcBindBox')) {
            box.innerHTML = renderBindBanner(res.state, res.msg, '', null);
            bindSiteEvents();
          }
        } finally {
          if (requestVersion === bindRefreshVersion) bindRefreshBusy = false;
          if (requestVersion === bindRefreshVersion && $('gcCheckBindBtn')) {
            $('gcCheckBindBtn').disabled = false;
            $('gcCheckBindBtn').textContent = origBtnText || '刷新三站绑定状态';
          }
        }
        return;
      }

      const round = String((state.gcBindRound = (state.gcBindRound || 0) + 1));
      liveDetail.hoh_checking = true;
      liveDetail.aidev_checking = true;
      liveDetail.harmony_checking = true;
      box.innerHTML = renderBindBanner('info', '正在并发核对三站绑定状态…', userNow, liveDetail);
      bindSiteEvents();

      let lastMerged = null;
      const sites = ['hoh', 'aidev', 'harmony'];
      await Promise.allSettled(sites.map(async (siteKey) => {
        try {
          const res = await api(`/api/accounts/gitcode/bindstate?id=${encodeURIComponent(acc.id)}&site=${siteKey}&round=${encodeURIComponent(round)}`, { timeoutMs: 95000 });
          if (res.error) throw new Error(res.error);
          if (requestVersion !== bindRefreshVersion || !$('gcBindBox')) return;
          liveDetail[`${siteKey}_checking`] = false;
          liveDetail[`${siteKey}_bound`] = !!res[`${siteKey}_bound`];
          liveDetail[`${siteKey}_user`] = res[`${siteKey}_user`] || '';
          liveDetail[`${siteKey}_err`] = res[`${siteKey}_err`] || '';
          lastMerged = res;
          const uname = res.hoh_user || res.aidev_user || res.harmony_user || userNow;
          const anyPending = liveDetail.hoh_checking || liveDetail.aidev_checking || liveDetail.harmony_checking;
          const topState = anyPending ? 'info' : (res.state || 'info');
          const completed = sites.filter((key) => !liveDetail[`${key}_checking`]).length;
          const topMsg = anyPending ? `正在核对三站绑定状态（已完成 ${completed}/3），其余站点核对中…` : res.msg;
          state.gcDetailCache[acc.id] = {
            hoh_bound: liveDetail.hoh_bound, hoh_user: liveDetail.hoh_user, hoh_err: liveDetail.hoh_err,
            aidev_bound: liveDetail.aidev_bound, aidev_user: liveDetail.aidev_user, aidev_err: liveDetail.aidev_err,
            harmony_bound: liveDetail.harmony_bound, harmony_user: liveDetail.harmony_user, harmony_err: liveDetail.harmony_err,
          };
          box.innerHTML = renderBindBanner(topState, topMsg, uname, liveDetail);
          bindSiteEvents();
        } catch (e) {
          if (requestVersion !== bindRefreshVersion || !$('gcBindBox')) return;
          liveDetail[`${siteKey}_checking`] = false;
          liveDetail[`${siteKey}_err`] = e.message || '请求超时或异常';
          const anyPending = sites.some((key) => liveDetail[`${key}_checking`]);
          box.innerHTML = renderBindBanner(anyPending ? 'info' : 'partial', '部分站点核对异常，请查看各行详情', userNow, liveDetail);
          bindSiteEvents();
        }
      }));

      if (requestVersion !== bindRefreshVersion) return;
      if ($('gcBindBox') && lastMerged && lastMerged.all_done) {
        const uname = lastMerged.hoh_user || lastMerged.aidev_user || lastMerged.harmony_user || userNow;
        box.innerHTML = renderBindBanner(lastMerged.state, lastMerged.msg, uname, liveDetail);
        bindSiteEvents();
      }
      if (lastBindSuccess && $('gcActionMsg')) {
        const failedSites = sites.filter((key) => liveDetail[`${key}_err`]);
        const msgEl = $('gcActionMsg');
        if (failedSites.length) {
          msgEl.className = 'inline-alert warn';
          msgEl.textContent = `⚠ 刚才操作结果：${lastBindSuccess.msg}；随后${failedSites.includes(lastBindSuccess.siteKey) ? '该站点' : '其他站点'}状态刷新失败，本次无法重新确认，并不表示刚才绑定失败或已解绑。请重试查询。`;
        } else if (!liveDetail[`${lastBindSuccess.siteKey}_bound`]) {
          msgEl.className = 'inline-alert warn';
          msgEl.textContent = `⚠ 刚才操作结果：${lastBindSuccess.msg}；随后查询尚未确认该站点绑定生效，请稍后重试查询。`;
        } else {
          msgEl.className = 'inline-alert ok';
          msgEl.textContent = `✅ ${lastBindSuccess.msg}（本次刷新已确认）`;
        }
      }
      bindRefreshBusy = false;
      bindSiteEvents();
      state.sigs.accounts = '';
      refreshOverview();
      if ($('gcCheckBindBtn')) {
        $('gcCheckBindBtn').disabled = false;
        $('gcCheckBindBtn').textContent = origBtnText || '刷新三站绑定状态';
      }
    };

    $('gcCheckBindBtn').onclick = refreshBindState;
    if (acc.gitcode_user) {
      refreshBindState();
    }

    $('gcSaveLoginBtn').onclick = async () => {
      if (credentialsBusy) return;
      const user = $('gcUserInput').value.trim();
      const password = $('gcPassInput').value;
      const msgEl = $('gcActionMsg');
      lastBindSuccess = null;
      msgEl.className = 'inline-alert info';
      msgEl.textContent = isLinux
        ? '正在验证并保存 GitCode（若触发滑块，请点下方「打开远程桌面 (noVNC)」查看并完成；验证成功前不会保存输入）…'
        : '正在验证并保存 GitCode（若触发滑块请在弹出的 Chrome 中完成；验证成功前不会保存输入）…';
      msgEl.classList.remove('hidden');
      let verified = false;
      try {
        const res = await verifyAndSaveGitCode(user, password);
        verified = true;
        msgEl.className = 'inline-alert ok';
        msgEl.textContent = `✅ GitCode 已验证并保存：${res.gitcode_username}（上方三站绑定关系将另行核对）`;
        toast('GitCode 已验证并保存', 'ok');
        await refreshBindState();
      } catch (e) {
        if (!verified) {
          showCredentialFailure(e);
        } else {
          msgEl.className = 'inline-alert warn';
          msgEl.textContent = 'GitCode 已验证并保存，但三站绑定状态刷新失败，请稍后重试查询。';
        }
      }
    };
  }

  // Account task selection; all automation decisions are enforced by the server.
  const taskPolicy = {tab:'times', accountId:'', tasks:[], enabled:{}, loaded:false, busy:false, request:0, accountSig:'', saved:{}};
  function setSchedulerTab(tab) {
    taskPolicy.tab=tab;
    document.querySelectorAll('[data-scheduler-tab]').forEach(b=>{const active=b.dataset.schedulerTab===tab;b.classList.toggle('active',active);b.setAttribute('aria-selected',String(active));});
    $('schedulerTimesPanel').classList.toggle('hidden',tab!=='times');
    $('schedulerTasksPanel').classList.toggle('hidden',tab!=='tasks');
    if(tab==='tasks'){syncTaskPolicyAccounts();if(taskPolicy.accountId&&!taskPolicy.loaded&&!taskPolicy.busy)loadTaskPolicy();}
  }
  function syncTaskPolicyAccounts() {
    const accounts=state.overview?.accounts||[];
    const select=$('taskPolicyAccountSelect');if(!select)return;
    const sig=JSON.stringify(accounts.map(a=>[a.id,a.remark,a.username]));
    if(sig!==taskPolicy.accountSig){taskPolicy.accountSig=sig;select.innerHTML=accounts.length?accounts.map(a=>`<option value="${esc(a.id)}">${esc(a.remark||a.username||a.id)} · ${esc(a.id)}</option>`).join(''):'<option value="">暂无账号</option>';}
    if(!accounts.some(a=>a.id===taskPolicy.accountId)){taskPolicy.accountId=accounts[0]?.id||'';taskPolicy.loaded=false;taskPolicy.request++;taskPolicy.busy=false;}
    select.value=taskPolicy.accountId;
    $('taskPolicyEmpty').classList.toggle('hidden',!!accounts.length);
    $('taskPolicyEditor').classList.toggle('hidden',!accounts.length);
    if(taskPolicy.loaded){renderTaskPolicy();}else{updateTaskPolicyActionButtons();}
  }
  function updateTaskPolicyActionButtons() {
    const accounts=state.overview?.accounts||[];
    const multi=accounts.length>1;
    const saveBtn=$('taskPolicySave');
    if(saveBtn){
      saveBtn.disabled=!taskPolicy.loaded||taskPolicy.busy;
      saveBtn.textContent=multi?'保存当前账号':'保存配置';
    }
    const applyAllBtn=$('taskPolicyApplyAll');
    if(applyAllBtn){
      applyAllBtn.classList.toggle('hidden',!multi);
      applyAllBtn.disabled=!taskPolicy.loaded||taskPolicy.busy||!multi;
      applyAllBtn.textContent=multi?`应用到全部账号 (${accounts.length})`:'应用到全部账号';
    }
  }
  function renderTaskPolicy() {
    const groups=[['daily','每日任务'],['weekly','每周任务'],['monthly','每月任务']];
    const accounts=state.overview?.accounts||[];
    const currentAcc=accounts.find(a=>a.id===taskPolicy.accountId);
    const currentLabel=currentAcc?(currentAcc.remark||currentAcc.username||currentAcc.id):taskPolicy.accountId;
    const count=taskPolicy.tasks.filter(t=>taskPolicy.enabled[t.key]).length;
    $('taskPolicyCards').innerHTML=groups.map(([cycle,label])=>{const tasks=taskPolicy.tasks.filter(t=>t.cycle===cycle);const n=tasks.filter(t=>taskPolicy.enabled[t.key]).length;return `<div class="card task-policy-card"><div class="card-header"><div><h3>${label}</h3><p class="card-sub">${n} / ${tasks.length} 已开启</p></div></div>${tasks.map(t=>`<label class="task-policy-row"><span><strong>${esc(t.label)}</strong><small>${esc(t.mode)} · ${esc(t.reward)}</small></span><span class="switch-toggle"><input type="checkbox" data-task-key="${esc(t.key)}" ${taskPolicy.enabled[t.key]?'checked':''} ${taskPolicy.busy?'disabled':''}><span class="switch-slider"></span></span></label>`).join('')}</div>`}).join('');
    $('taskPolicyEnabledSummary').textContent=`已开启 ${count} / ${taskPolicy.tasks.length} 项任务`;
    const cycleSummary=groups.map(([c,l])=>`${l} ${taskPolicy.tasks.filter(t=>t.cycle===c&&taskPolicy.enabled[t.key]).length} 项`).join(' · ');
    $('taskPolicyEnabledDetail').textContent=(accounts.length>1&&currentLabel?`当前账号：${currentLabel} · `:'')+cycleSummary;
    $('taskPolicyPresetLabel').textContent=(taskPolicy.loaded && JSON.stringify(taskPolicy.enabled)!==JSON.stringify(taskPolicy.saved)?'有未保存更改 · ':'')+(count===taskPolicy.tasks.length?'当前：全部开启':count===2&&taskPolicy.enabled.daily_login&&taskPolicy.enabled.codearts_daily_sign?'当前：仅签到':'当前：自定义配置');
    updateTaskPolicyActionButtons();
    document.querySelectorAll('[data-task-key]').forEach(input=>input.onchange=()=>{taskPolicy.enabled[input.dataset.taskKey]=input.checked;renderTaskPolicy();});
  }
  async function loadTaskPolicy() {
    if(!taskPolicy.accountId)return;
    const id=taskPolicy.accountId,request=++taskPolicy.request;
    taskPolicy.busy=true;taskPolicy.loaded=false;updateTaskPolicyActionButtons();
    const msg=$('taskPolicyMessage');msg.className='inline-alert info';msg.textContent='正在读取任务配置…';
    try{const res=await api(`/api/accounts/task-policy?id=${encodeURIComponent(id)}`);if(request!==taskPolicy.request)return;if(res.error)throw Error(res.error);taskPolicy.tasks=res.tasks;taskPolicy.enabled={...res.enabled};taskPolicy.saved={...res.enabled};taskPolicy.loaded=true;msg.className='inline-alert info hidden';}
    catch(e){if(request===taskPolicy.request){msg.className='inline-alert error';msg.textContent=e.message;}}
    finally{if(request===taskPolicy.request){taskPolicy.busy=false;renderTaskPolicy();}}
  }
  async function saveTaskPolicy(applyAll=false) {
    if(!taskPolicy.loaded||taskPolicy.busy)return;
    const id=taskPolicy.accountId,request=++taskPolicy.request;
    const enabled={...taskPolicy.enabled};taskPolicy.busy=true;renderTaskPolicy();
    const msg=$('taskPolicyMessage');
    const payload=applyAll?{id,apply_all:true,enabled}:{id,enabled};
    try{
      const res=await api('/api/accounts/task-policy',{method:'POST',body:JSON.stringify(payload)});
      if(res.error)throw Error(res.error);
      if(request!==taskPolicy.request)return;
      taskPolicy.saved={...enabled};
      const appliedCount=res.applied_count||(state.overview?.accounts?.length||1);
      msg.className='inline-alert ok';
      msg.textContent=applyAll?`已将当前任务配置同步应用到全部 ${appliedCount} 个账号，后续执行按此配置生效。`:'任务配置已保存，后续执行按此配置生效。';
      state.sigs.pipe='';state.sigs.overPipe='';
      await refreshOverview();
      toast(applyAll?`任务配置已应用到全部 ${appliedCount} 个账号`:'任务配置已保存','ok');
    }
    catch(e){if(request===taskPolicy.request){msg.className='inline-alert error';msg.textContent=e.message;}}
    finally{if(request===taskPolicy.request){taskPolicy.busy=false;renderTaskPolicy();}}
  }
  document.querySelectorAll('[data-scheduler-tab]').forEach(b=>b.onclick=()=>setSchedulerTab(b.dataset.schedulerTab));
  if ($('btnOpenTaskSelection')) $('btnOpenTaskSelection').addEventListener('click', () => setSchedulerTab('tasks'));
  $('taskPolicyAccountSelect').onchange=()=>{taskPolicy.accountId=$('taskPolicyAccountSelect').value;taskPolicy.loaded=false;loadTaskPolicy();};
  $('taskPolicyAddAccount').onclick=()=>{$('btnOpenAddAccount').click();};
  $('taskPolicyReload').onclick=()=>loadTaskPolicy();
  document.querySelectorAll('[data-task-policy-preset]').forEach(b=>b.onclick=()=>{
    if(!taskPolicy.loaded||taskPolicy.busy)return;
    const preset=b.dataset.taskPolicyPreset;
    if(preset==='custom')return;
    taskPolicy.tasks.forEach(t=>{taskPolicy.enabled[t.key]=preset==='all'?true:preset==='sign'?(t.key==='daily_login'||t.key==='codearts_daily_sign'):!t.gitcode;});renderTaskPolicy();
  });
  $('taskPolicySave').onclick=()=>saveTaskPolicy(false);
  if($('taskPolicyApplyAll'))$('taskPolicyApplyAll').onclick=()=>saveTaskPolicy(true);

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
  const PUSH_CHANNELS = ['feishu', 'email', 'dingtalk', 'wecom', 'telegram', 'bark', 'pushplus', 'serverchan', 'webhook'];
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
      const serverchan = res.serverchan || {};
      const webhook = res.webhook || {};
      const ev = res.events || {};

      // One channel summary, independent of the selected form.
      const activeNames = Array.isArray(res.active_channels) ? res.active_channels : [];
      const activeCount = Number(res.active_count ?? activeNames.length);
      $('pushActiveSummaryBadge').textContent = activeCount > 0 ? `已启用 ${activeCount} 个通道` : '尚未启用通道';
      $('pushActiveChannels').replaceChildren(...activeNames.map((name) => {
        const badge = document.createElement('span');
        badge.className = 'badge badge-cyan';
        badge.textContent = name;
        return badge;
      }));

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

      // ServerChan Turbo
      $('serverchanEnabledCheck').checked = !!serverchan.enabled;
      $('serverchanChannelInput').value = serverchan.channel || '';
      $('serverchanNoipCheck').checked = !!serverchan.noip;
      $('serverchanSendkeyHint').textContent = serverchan.has_sendkey
        ? `当前 SendKey：${serverchan.sendkey_masked || '已保存'}（留空保存保留原密钥）`
        : '当前 SendKey：尚未配置（留空保存保留原密钥）。';
      setChannelStatusBadges('serverchan', 'serverchanStatusBadge', !!serverchan.configured, !!serverchan.enabled);

      // Generic Webhook
      $('webhookEnabledCheck').checked = !!webhook.enabled;
      const whMethod = ['POST', 'GET', 'PUT'].includes((webhook.method || '').toUpperCase()) ? webhook.method.toUpperCase() : 'POST';
      $('webhookMethodSelect').value = whMethod;
      $('webhookContentTypeSelect').value = ['json', 'form', 'text'].includes(webhook.content_type) ? webhook.content_type : 'json';
      $('webhookBodyTemplateInput').value = webhook.body_template || '';
      $('webhookUrlHint').textContent = webhook.has_url
        ? `当前地址：${webhook.url_masked || '已保存'}（留空保存保留原地址）`
        : '当前地址：尚未配置（留空保存保留原地址）';
      $('webhookHeadersHint').textContent = webhook.has_headers
        ? `已配置请求头：${webhook.headers_masked || '已保存'}（留空保存保留原配置）`
        : '未配置自定义请求头（留空保存保留原配置）';
      $('webhookClearHeadersWrap').classList.toggle('hidden', !webhook.has_headers);
      $('webhookClearHeadersCheck').checked = false;
      $('webhookSecretHint').textContent = webhook.has_secret
        ? '当前状态：已配置 HMAC-SHA256 签名密钥（留空保留原密钥）'
        : '未开启 HMAC-SHA256 签名（留空保存保留原密钥）';
      $('webhookClearSecretWrap').classList.toggle('hidden', !webhook.has_secret);
      $('webhookClearSecretCheck').checked = false;
      syncWebhookMethodUI();
      setChannelStatusBadges('webhook', 'webhookStatusBadge', !!webhook.configured, !!webhook.enabled);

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
          ['serverchan', serverchan.configured && serverchan.enabled],
          ['webhook', webhook.configured && webhook.enabled],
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

  $('serverchanForm').addEventListener('submit', async (ev) => {
    ev.preventDefault();
    const res = await api('/api/pushplus/save', {
      method: 'POST',
      body: JSON.stringify({
        channel: 'serverchan',
        serverchan: {
          enabled: $('serverchanEnabledCheck').checked,
          sendkey: $('serverchanSendkeyInput').value.trim(),
          channel: $('serverchanChannelInput').value.trim(),
          noip: $('serverchanNoipCheck').checked,
        },
        events: readPushEventsPayload(),
      }),
    });
    if (res.error) return toast(res.error, 'err');
    $('serverchanSendkeyInput').value = '';
    toast('Server酱 配置已保存', 'ok');
    await loadPushConfig();
    await refreshOverview();
  });

  function syncWebhookMethodUI() {
    const isGet = $('webhookMethodSelect').value === 'GET';
    $('webhookContentTypeGroup').classList.toggle('hidden', isGet);
    $('webhookBodyGroup').classList.toggle('hidden', isGet);
  }
  $('webhookMethodSelect').addEventListener('change', syncWebhookMethodUI);

  $('webhookForm').addEventListener('submit', async (ev) => {
    ev.preventDefault();
    const res = await api('/api/pushplus/save', {
      method: 'POST',
      body: JSON.stringify({
        channel: 'webhook',
        webhook: {
          enabled: $('webhookEnabledCheck').checked,
          url: $('webhookUrlInput').value.trim(),
          method: $('webhookMethodSelect').value,
          content_type: $('webhookContentTypeSelect').value,
          body_template: $('webhookBodyTemplateInput').value.trim(),
          headers: $('webhookHeadersInput').value.trim(),
          clear_headers: $('webhookClearHeadersCheck').checked,
          secret: $('webhookSecretInput').value.trim(),
          clear_secret: $('webhookClearSecretCheck').checked,
        },
        events: readPushEventsPayload(),
      }),
    });
    if (res.error) return toast(res.error, 'err');
    $('webhookUrlInput').value = '';
    $('webhookHeadersInput').value = '';
    $('webhookSecretInput').value = '';
    toast('通用 Webhook 配置已保存', 'ok');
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
  $('btnTestServerchan').addEventListener('click', () => runPushTest('btnTestServerchan', 'serverchan', 'Server酱 测试推送已发送'));
  $('btnTestWebhook').addEventListener('click', () => runPushTest('btnTestWebhook', 'webhook', 'Webhook 测试推送已发送'));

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
  $('btnClearServerchan').addEventListener('click', () => clearPushChannel('serverchan', 'clear_serverchan', 'Server酱'));
  $('btnClearWebhook').addEventListener('click', () => clearPushChannel('webhook', 'clear_webhook', '通用 Webhook'));

  // ===== Logs View =====
  let loadedLogs = null;
  let lastFilteredLogs = [];
  let logLoadInFlight = false;
  let logLoadFailed = false;
  const logKeywords = {
    keepalive: /keepalive|保活|sso|自动登录|重登|巡检/i,
    daily: /daily|weekly|monthly|aidev|star|step|codearts|码道|单步|定时|任务|日常|周常|月度|展览馆|鸿蒙|签到|补齐/i,
    push: /推送|bark|pushplus|飞书|邮箱|smtp|钉钉|企业微信|telegram|serverchan|server酱|webhook/i,
  };

  function isLogIssue(entry) {
    return entry.level === 'error' || entry.level === 'warn';
  }

  function renderFilteredLogs() {
    const container = $('fullLogTerminal');
    const count = $('logCountBadge');
    if (loadedLogs === null) {
      count.textContent = logLoadFailed ? '读取失败' : '正在读取日志…';
      container.innerHTML = `<p class="comms-log-empty">${logLoadFailed ? '无法读取日志，请点击刷新。' : '正在读取日志…'}</p>`;
      return;
    }
    const id = $('logsAccountStrip').value;
    const accountPattern = id ? new RegExp(`(?:^|[^\\w@.+-])${id.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}(?:$|[^\\w@.+-])`, 'i') : null;
    const matches = loadedLogs.filter((e) => !accountPattern || accountPattern.test(e.message || e.raw || ''));
    const issues = matches.filter(isLogIssue);
    const badge = $('logErrorCountBadge');
    badge.textContent = String(issues.length);
    badge.classList.toggle('hidden', !issues.length);

    const latestIssue = issues[issues.length - 1];
    $('logLatestIssue').classList.toggle('hidden', !latestIssue || state.logFilter === 'error');
    if (latestIssue) {
      setTextIfChanged($('logLatestIssueTime'), latestIssue.time || '');
      setTextIfChanged($('logLatestIssueMessage'), latestIssue.message || latestIssue.raw || '');
    }

    const search = state.logSearch.toLowerCase();
    lastFilteredLogs = matches.filter((e) => {
      const tag = normalizeLogTag(e.tag);
      const text = `${e.tag || ''} ${tag.label} ${e.message || e.raw || ''}`;
      if (state.logFilter === 'error' && !isLogIssue(e)) return false;
      if (state.logFilter !== 'all' && state.logFilter !== 'error' && !logKeywords[state.logFilter]?.test(text)) return false;
      return !search || `${e.time || ''} ${text}`.toLowerCase().includes(search);
    });
    const visible = lastFilteredLogs.slice(-250);
    setTextIfChanged(count, `显示 ${visible.length} / ${lastFilteredLogs.length} 条${logLoadFailed ? ' · 刷新失败，仍显示上次结果' : ''}`);
    $('btnExportLogs').disabled = !lastFilteredLogs.length;
    const sig = JSON.stringify(visible);
    if (state.sigs.fullLogs === sig) return;
    state.sigs.fullLogs = sig;
    const scrollTop = container.scrollTop;
    container.innerHTML = visible.map((e) => {
      const tag = normalizeLogTag(e.tag);
      const rawMsg = String(e.message || e.raw || '');
      let level = ['warn', 'error', 'ok'].includes(e.level) ? e.level : 'info';
      if (level === 'info') {
        if (/失败|错误|异常|未完成|超时|掉线|失效|拒绝/.test(rawMsg)) level = 'error';
        else if (/跳过|已关闭|尚未启用|暂停/.test(rawMsg)) level = 'warn';
        else if (/已完成|成功|已领取|已保存|正常/.test(rawMsg)) level = 'ok';
      }
      return `<div class="comms-log-row"><time class="comms-log-time">${esc(e.time || '—')}</time><span class="log-tag ${tag.cls}">${esc(tag.label)}</span><span class="comms-log-message log-${level}">${esc(e.message || e.raw || '')}</span></div>`;
    }).join('') || `<p class="comms-log-empty">${loadedLogs.length ? '没有符合筛选条件的日志。' : '暂无日志。'}</p>`;
    container.scrollTop = state.logAutoScroll ? container.scrollHeight : scrollTop;
  }

  async function loadFullLogs() {
    if (logLoadInFlight) return;
    logLoadInFlight = true;
    $('btnRefreshLogs').disabled = true;
    try {
      const res = await api('/api/logs?name=service.log');
      // The backend may still supply its in-memory ring if the file is absent.
      if (!Array.isArray(res.entries)) throw new Error('读取日志失败');
      loadedLogs = res.entries;
      logLoadFailed = false;
    } catch {
      logLoadFailed = true;
    } finally {
      logLoadInFlight = false;
      $('btnRefreshLogs').disabled = false;
      renderFilteredLogs();
    }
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

  function setLogFilter(level) {
    state.logFilter = level;
    document.querySelectorAll('#logFilterChips .chip').forEach((chip) => {
      const active = chip.dataset.level === level;
      chip.classList.toggle('active', active);
      chip.setAttribute('aria-pressed', String(active));
    });
    renderFilteredLogs();
  }

  document.querySelectorAll('#logFilterChips .chip').forEach((chip) => {
    chip.addEventListener('click', () => setLogFilter(chip.dataset.level));
  });
  $('btnShowLogIssues').addEventListener('click', () => setLogFilter('error'));
  $('logsAccountStrip').addEventListener('change', renderFilteredLogs);
  $('logSearchInput').addEventListener('input', () => {
    state.logSearch = $('logSearchInput').value.trim();
    renderFilteredLogs();
  });
  $('btnToggleLogScroll').addEventListener('click', () => {
    state.logAutoScroll = !state.logAutoScroll;
    $('btnToggleLogScroll').textContent = `跟随最新：${state.logAutoScroll ? '开' : '关'}`;
    $('btnToggleLogScroll').setAttribute('aria-pressed', String(state.logAutoScroll));
    if (state.logAutoScroll) $('fullLogTerminal').scrollTop = $('fullLogTerminal').scrollHeight;
  });
  $('btnRefreshLogs').addEventListener('click', loadFullLogs);

  initAuth();
})();
