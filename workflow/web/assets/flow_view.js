// 流程执行路径查看页（/flow-view）：渲染根链流程图，并按 trace_id 高亮执行路径。
// 用法：/flow-view?project=yangloan&chain_id=R000012&trace_id=xxx
// 带 sub_chain_id 时改画该子链的节点图，执行路径只看该子链里节点的日志：/flow-view?project=xx&chain_id=R000012&sub_chain_id=S000003&trace_id=xxx
// 带 trace_id 时画当时执行的发布版本；草稿执行没有快照，画当前编排。
// 免登录嵌入：在编排页生成分享链接，地址里带 share=<只读分享 token>，此时只走 /api/flow-view/shared 一个接口。
// 按根链分享的 token 不绑 trace，地址里的 trace_id 可换成该根链下任意一次执行；早期按单次执行分享的 token 仍只看绑定的那条。
// 独立轻量实现，不依赖 common.js；节点配色、标签、路径高亮规则与编排页 Live Preview 保持一致。
(function () {
  'use strict';

  const params = new URLSearchParams(location.search);
  const project = (params.get('project') || '').trim();
  const chainId = (params.get('chain_id') || '').trim();
  const subChainId = (params.get('sub_chain_id') || '').trim();
  let traceId = (params.get('trace_id') || '').trim();
  const shareToken = (params.get('share') || '').trim();

  const $ = id => document.getElementById(id);
  let idMap = {};      // 实例 ID -> mermaid 安全 ID
  let baseSize = null; // SVG 原始尺寸 { w, h }
  let scale = 1;

  function esc(s) {
    if (s === null || s === undefined) return '';
    return String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;');
  }
  // Mermaid 标签内文本转义（实体写法，避免破坏标签语法）
  function escMermaidText(s) {
    if (s === null || s === undefined) return '';
    const map = { '&': '#amp;', '<': '#lt;', '>': '#gt;', '"': '#quot;', "'": '#39;', '#': '#35;', ';': '#59;' };
    return String(s).replace(/[&<>"'#;]/g, c => map[c]);
  }
  function parseJSON(v, def) {
    if (v === null || v === undefined || v === '') return def;
    if (typeof v !== 'string') return v;
    try { return JSON.parse(v); } catch (e) { return def; }
  }
  function splitIds(s) {
    return String(s || '').split(',').map(x => x.trim()).filter(Boolean);
  }

  function showMsg(html) {
    const el = $('fv-msg');
    el.innerHTML = html;
    el.style.display = html ? '' : 'none';
  }

  async function api(path) {
    const sep = path.includes('?') ? '&' : '?';
    const res = await fetch(path + sep + 'project=' + encodeURIComponent(project), { credentials: 'same-origin' });
    let data = null;
    try { data = await res.json(); } catch (e) { data = null; }
    if (!res.ok) {
      const err = new Error((data && data.error) || res.statusText);
      err.status = res.status;
      throw err;
    }
    return data;
  }

  // ---------- 构建 Mermaid ----------
  const KIND_PALETTE = {
    condition: { fill: '#dcfce7', stroke: '#16a34a', color: '#14532d' }, // 查询获取=浅绿
    action: { fill: '#fee2e2', stroke: '#dc2626', color: '#7f1d1d' },    // 策略执行=淡红
    return: { fill: '#fef9c3', stroke: '#ca8a04', color: '#713f12' },    // 返回值节点=浅黄
    call: { fill: '#e0f2fe', stroke: '#0891b2', color: '#164e63' },      // 调用根链=浅青
    input: { fill: '#f3e8ff', stroke: '#9333ea', color: '#581c87' },     // 参数输入=浅紫
  };
  const KIND_FALLBACK = { fill: '#f3f4f6', stroke: '#9ca3af', color: '#374151' };
  const CONDSWITCH_FILL = { fill: '#dbeafe', stroke: '#2563eb', color: '#1e3a8a' }; // 条件分支节点（custom/CondSwitch）=淡蓝

  // trace 可选：传入时在执行过的节点标签下显示耗时
  function buildMermaid(chain, nodeDefs, subChains, trace) {
    const nodeIds = splitIds(chain.node_ids);
    const subIds = splitIds(chain.sub_chain_ids);
    const conns = parseJSON(chain.connections_data, []) || [];
    const nameOv = parseJSON(chain.node_name_overrides, {}) || {};
    const switchOv = parseJSON(chain.node_switch_overrides, {}) || {};
    const dsl = parseJSON(chain.dsl_json, {}) || {};
    let dslNodes = ((dsl.metadata || {}).nodes) || [];
    if (!dslNodes.length) dslNodes = ((dsl.ruleChain || {}).nodes) || [];
    const dslById = {};
    dslNodes.forEach(n => { if (n && n.id) dslById[n.id] = n; });
    const defById = {};
    (nodeDefs || []).forEach(n => { if (n && n.node_id) defById[n.node_id] = n; });

    const allIds = new Set([...nodeIds, ...subIds]);
    conns.forEach(c => { allIds.add(c.from_id); allIds.add(c.to_id); });
    const subKindById = {};
    (subChains || []).forEach(s => { if (s && s.chain_id) subKindById[s.chain_id] = s.kind; });
    const nodeSet = new Set(nodeIds);
    const subSet = new Set(subIds);

    idMap = {};
    const used = new Set();
    let counter = 0;
    allIds.forEach(id => {
      let safe = String(id).replace(/[^a-zA-Z0-9_一-鿿]/g, '_');
      if (!safe || /^\d/.test(safe)) safe = 'id' + safe;
      while (used.has(safe)) safe = safe + '_' + (++counter);
      used.add(safe);
      idMap[id] = safe;
    });

    const lines = ['flowchart TD'];
    const kindSafeIds = {};
    const subKindSafeIds = {};
    nodeSet.forEach(id => {
      const safe = idMap[id];
      const baseId = id.indexOf('__') >= 0 ? id.split('__')[0] : id;
      const def = defById[baseId] || null;
      const dn = dslById[id] || null;
      const type = (def && def.type) || (dn && dn.type) || '';
      const cfg = (dn && dn.configuration) || {};
      const name = (nameOv[id] && String(nameOv[id]).trim()) || (dn && dn.name) || (def && def.name) || baseId;
      const isReturn = type === 'custom/ReturnValue';
      const kind = isReturn ? 'return' : ((def && def.kind) || 'action');
      let expr = '';
      if (type === 'custom/Activity' || type === 'custom/CondSwitch') {
        expr = Object.prototype.hasOwnProperty.call(switchOv, id) ? switchOv[id]
          : ((cfg.node_config && cfg.node_config.switch_condition) || '');
        expr = String(expr || '').replace(/\s+/g, ' ').trim();
      }
      // routing 只决定「🔀路由」标记；淡蓝专属于 custom/CondSwitch，普通节点带 switch_condition 也按 kind 着色
      const routing = !isReturn && (!!(def && def.has_switch_condition) || expr !== '');
      const clsName = 'nodeKind_' + kind.replace(/[^a-zA-Z0-9_]/g, '_') + (type === 'custom/CondSwitch' ? '_condswitch' : '');
      const routeMark = routing ? " <span class='orch-route-mark'>🔀路由</span>" : '';
      let label = `<b>${routeMark}⚙ ${esc(name)}</b><br/><small>NodeId: ${esc(baseId)}</small>`;
      if (id !== baseId) label += `<br/><small>Id: ${esc(id)}</small>`;
      if (type === 'custom/RootChainCall' && cfg.target_chain_id) label += `<br/><small>→ 调用根链: ${esc(cfg.target_chain_id)}</small>`;
      if (expr) label += `<span class='orch-sw-cond'>⑂ ${escMermaidText(expr)}</span>`;
      const durText = trace && trace.nodes[id] ? traceDurText(trace.nodes[id]) : '';
      if (durText) label += `<br/><span class='fv-dur'>⏱ ${esc(durText)}</span>`;
      lines.push(`    ${safe}["${label}"]`);
      (kindSafeIds[clsName] = kindSafeIds[clsName] || []).push(safe);
    });
    subSet.forEach(id => {
      const dn = dslById[id];
      const name = (dn && dn.name) || '';
      lines.push(`    ${idMap[id]}["<b>🔗 ${esc(name || id)}</b>${name ? '<br/><small>' + esc(id) + '</small>' : ''}"]`);
      const subKind = subKindById[id.split('__')[0]] === 'action' ? 'action' : 'condition';
      (subKindSafeIds[subKind] = subKindSafeIds[subKind] || []).push(idMap[id]);
    });
    allIds.forEach(id => {
      if (!nodeSet.has(id) && !subSet.has(id)) lines.push(`    ${idMap[id]}["<b>? ${esc(id)}</b>"]`);
    });
    // 相同 from->to 的连线合并为一条，关系类型逗号分隔
    const merged = [];
    const mergedMap = {};
    conns.forEach(c => {
      const from = idMap[c.from_id];
      const to = idMap[c.to_id];
      if (!from || !to) return;
      const key = c.from_id + '|' + c.to_id;
      const t = c.type || 'Success';
      if (mergedMap[key]) {
        if (!mergedMap[key].types.includes(t)) mergedMap[key].types.push(t);
      } else {
        mergedMap[key] = { from: from, to: to, types: [t] };
        merged.push(mergedMap[key]);
      }
    });
    merged.forEach(m => lines.push(`    ${m.from} -->|${m.types.join(',')}| ${m.to}`));
    Object.keys(kindSafeIds).forEach(clsName => {
      const condSwitch = clsName.endsWith('_condswitch');
      const baseKey = clsName.replace(/^nodeKind_/, '').replace(/_condswitch$/, '');
      const c = condSwitch ? CONDSWITCH_FILL : (KIND_PALETTE[baseKey] || KIND_FALLBACK);
      lines.push(`    classDef ${clsName} fill:${c.fill},stroke:${c.stroke},color:${c.color},stroke-width:2px,text-align:left`);
      lines.push(`    class ${kindSafeIds[clsName].join(',')} ${clsName}`);
    });
    // 子链与普通节点同为长方形、按大类同配色，只用加粗边框区分
    Object.keys(subKindSafeIds).forEach(kind => {
      const c = KIND_PALETTE[kind];
      lines.push(`    classDef subKind_${kind} fill:${c.fill},stroke:${c.stroke},color:${c.color},stroke-width:4px,text-align:left`);
      lines.push(`    class ${subKindSafeIds[kind].join(',')} subKind_${kind}`);
    });
    return { syntax: lines.join('\n'), graphIds: new Set([...nodeIds, ...subIds]), conns: conns };
  }

  // ---------- 执行路径 ----------
  async function fetchTraceLogs() {
    const pageSize = 200;
    let all = [];
    for (let page = 1; page <= 5; page++) {
      const q = new URLSearchParams({ trace_id: traceId, page: String(page), page_size: String(pageSize) });
      if (chainId) q.set('root_chain_id', chainId);
      if (subChainId) q.set('chain_id', subChainId);
      const resp = await api('/api/node-logs?' + q.toString());
      const list = (resp && resp.list) || [];
      all = all.concat(list);
      if (list.length < pageSize || all.length >= ((resp && resp.total) || 0)) break;
    }
    return all;
  }

  // 日志时间（毫秒）：优先 created_at，解析不了时用秒级 timestamp
  function logTimeMs(r) {
    const ms = Date.parse(r.created_at || '');
    return isNaN(ms) ? (Number(r.timestamp) || 0) * 1000 : ms;
  }

  // 去掉汇总行，按执行时间正序
  function sortTraceLogs(all) {
    all = (all || []).filter(r => r && r.node_id && r.level !== 'flow_total');
    all.sort((a, b) => (logTimeMs(a) - logTimeMs(b)) || ((a.id || 0) - (b.id || 0)));
    return all;
  }

  // 流程执行时间：该 traceId 第一个节点日志的时间（logs 已按时间正序），格式 yyyy-MM-dd HH:mm:ss，取不到返回空串
  function traceStartText(logs) {
    const ms = logs && logs.length ? logTimeMs(logs[0]) : 0;
    if (!ms) return '';
    const d = new Date(ms);
    const pad = n => String(n).padStart(2, '0');
    return d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()) + ' ' +
      pad(d.getHours()) + ':' + pad(d.getMinutes()) + ':' + pad(d.getSeconds());
  }

  // 整条执行总耗时（毫秒），算不出返回 -1（与 flow_image.go 的 flowTraceTotalMs 口径一致）：
  // 有 flow_total 汇总行时取其平均值；否则按执行过的节点求和，同一节点有多条日志（循环或同一 trace 多次执行）时取平均值
  function traceTotalMs(rawLogs, trace) {
    const totals = (rawLogs || []).filter(r => r && r.level === 'flow_total')
      .map(r => Number(r.duration_ms)).filter(d => isFinite(d) && d > 0); // 汇总行耗时为 0 视为未记录
    if (totals.length) return Math.round(totals.reduce((a, b) => a + b, 0) / totals.length);
    const nodes = Object.values((trace && trace.nodes) || {});
    if (!nodes.length) return -1;
    let total = 0;
    nodes.forEach(n => {
      const ds = (n.runs || []).map(r => Number(r.log.duration_ms)).map(d => (isFinite(d) && d > 0 ? d : 0));
      if (ds.length) total += ds.reduce((a, b) => a + b, 0) / ds.length;
    });
    return Math.round(total);
  }

  // 根链里参与画图的实例 ID 与连线（与 buildMermaid 口径一致），用于先算执行路径再画图
  function chainGraph(chain) {
    return {
      graphIds: new Set([...splitIds(chain.node_ids), ...splitIds(chain.sub_chain_ids)]),
      conns: parseJSON(chain.connections_data, []) || [],
    };
  }

  function fmtMs(ms) {
    const n = Number(ms);
    if (!isFinite(n) || n < 0) return '';
    if (n < 1000) return Math.round(n) + 'ms';
    if (n < 60000) return (n / 1000).toFixed(n < 10000 ? 2 : 1) + 's';
    return Math.floor(n / 60000) + 'm' + Math.round((n % 60000) / 1000) + 's';
  }
  // 节点耗时文本：执行一次直接显示；多次（循环等）显示每次耗时，超过 3 次只显示前 3 次与合计
  function traceDurText(info) {
    const ds = (info.runs || []).map(r => Number(r.log.duration_ms)).filter(d => isFinite(d) && d >= 0);
    if (!ds.length) return '';
    if (ds.length === 1) return fmtMs(ds[0]);
    const total = ds.reduce((a, b) => a + b, 0);
    const shown = ds.slice(0, 3).map(fmtMs).join(' / ') + (ds.length > 3 ? ' …' : '');
    return shown + '（' + ds.length + ' 次，共 ' + fmtMs(total) + '）';
  }

  function buildTracePath(logs, graphIds, conns) {
    const nodes = {};
    const steps = [];
    logs.forEach(r => {
      if (!graphIds.has(r.node_id)) return;
      const order = steps.length + 1;
      steps.push({ instId: r.node_id, order: order, log: r });
      const n = nodes[r.node_id] || (nodes[r.node_id] = { orders: [], error: false, runs: [] });
      n.orders.push(order);
      n.runs.push({ order: order, log: r });
      if (r.level === 'error' || r.error_msg) n.error = true;
    });
    const edges = new Set();
    steps.forEach(s => {
      const rel = s.log.relation_type || 'Success';
      conns.forEach(c => {
        if (c.from_id !== s.instId || (c.type || 'Success') !== rel) return;
        const target = nodes[c.to_id];
        if (target && target.orders.some(o => o > s.order)) edges.add(c.from_id + '|' + c.to_id);
      });
    });
    for (let i = 0; i + 1 < steps.length; i++) {
      const a = steps[i].instId;
      const b = steps[i + 1].instId;
      const hasOut = [...edges].some(k => k.startsWith(a + '|'));
      if (!hasOut && conns.some(c => c.from_id === a && c.to_id === b)) edges.add(a + '|' + b);
    }
    return { steps: steps, nodes: nodes, edges: edges };
  }

  function applyTraceHighlight(trace) {
    const svg = document.querySelector('#fv-graph svg');
    if (!svg || !trace || !trace.steps.length) return;
    const SVGNS = 'http://www.w3.org/2000/svg';
    const reEsc = x => String(x).replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
    svg.classList.add('fv-trace-on');
    let defs = svg.querySelector('defs');
    if (!defs) { defs = document.createElementNS(SVGNS, 'defs'); svg.insertBefore(defs, svg.firstChild); }
    const marker = document.createElementNS(SVGNS, 'marker');
    marker.setAttribute('id', 'fv-trace-arrow');
    marker.setAttribute('viewBox', '0 0 10 10');
    marker.setAttribute('refX', '9'); marker.setAttribute('refY', '5');
    marker.setAttribute('markerWidth', '5'); marker.setAttribute('markerHeight', '5');
    marker.setAttribute('orient', 'auto-start-reverse');
    marker.setAttribute('markerUnits', 'strokeWidth');
    const tip = document.createElementNS(SVGNS, 'path');
    tip.setAttribute('d', 'M 0 0 L 10 5 L 0 10 z');
    tip.setAttribute('fill', '#ef4444');
    marker.appendChild(tip);
    defs.appendChild(marker);

    const nodeGs = Array.from(svg.querySelectorAll('g.node'));
    Object.keys(trace.nodes).forEach(instId => {
      const safe = idMap[instId];
      if (!safe) return;
      const re = new RegExp('flowchart-' + reEsc(safe) + '-\\d+$');
      const g = nodeGs.find(x => re.test(x.id || ''));
      if (!g) return;
      const info = trace.nodes[instId];
      g.classList.add('fv-trace-node');
      bindNodeTip(g, info);
      g.querySelectorAll(':scope > .label-container, :scope > g > .label-container').forEach(shape => {
        shape.style.setProperty('stroke', info.error ? '#7f1d1d' : '#ef4444', 'important');
        shape.style.setProperty('stroke-width', '4px', 'important');
        if (info.error) shape.style.setProperty('stroke-dasharray', '6 3', 'important');
      });
    });
    const edgePaths = Array.from(svg.querySelectorAll('path[data-id]'));
    const labelEls = Array.from(svg.querySelectorAll('.edgeLabel [data-id], .edgeLabels [data-id]'));
    trace.edges.forEach(key => {
      const parts = key.split('|');
      const from = idMap[parts[0]];
      const to = idMap[parts[1]];
      if (!from || !to) return;
      const re = new RegExp('^L_' + reEsc(from) + '_' + reEsc(to) + '_\\d+$');
      edgePaths.filter(p => re.test(p.getAttribute('data-id') || '')).forEach(p => {
        p.classList.add('fv-trace-edge');
        p.setAttribute('marker-end', 'url(#fv-trace-arrow)');
      });
      labelEls.filter(l => re.test(l.getAttribute('data-id') || '')).forEach(l => {
        (l.closest('g.edgeLabel') || l).classList.add('fv-trace-label');
      });
    });
  }

  // ---------- 节点悬停：显示该节点本次执行的参数与返回值 ----------
  let tipHideTimer = null;
  const TIP_PAGE_SIZE = 10;
  // 当前浮层展示的节点及页码，翻页时据此重绘
  let tipState = { info: null, page: 1 };
  function prettyVal(v) {
    if (v === null || v === undefined || v === '') return '';
    let obj = v;
    if (typeof v === 'string') {
      try { obj = JSON.parse(v); } catch (e) { return v; }
    }
    if (obj === null || obj === undefined) return '';
    return typeof obj === 'string' ? obj : JSON.stringify(obj, null, 2);
  }
  function tipSection(title, val) {
    const text = prettyVal(val);
    return '<div class="fv-tip-sec">' + title + '</div>' +
      (text ? '<pre>' + esc(text) + '</pre>' : '<div class="fv-tip-empty">（无）</div>');
  }
  function tipPagerHTML(page, pages, total) {
    if (pages <= 1) return '';
    return '<div class="fv-tip-pager">' +
      '<button type="button" data-tip-page="' + (page - 1) + '"' + (page <= 1 ? ' disabled' : '') + '>上一页</button>' +
      '<span>第 ' + page + ' / ' + pages + ' 页 · 共执行 ' + total + ' 次</span>' +
      '<button type="button" data-tip-page="' + (page + 1) + '"' + (page >= pages ? ' disabled' : '') + '>下一页</button>' +
      '</div>';
  }
  function tipHTML(info, page) {
    const runs = info.runs || [];
    const pages = Math.max(1, Math.ceil(runs.length / TIP_PAGE_SIZE));
    const cur = Math.min(Math.max(1, page || 1), pages);
    const start = (cur - 1) * TIP_PAGE_SIZE;
    const parts = runs.slice(start, start + TIP_PAGE_SIZE).map(run => {
      const r = run.log;
      const head = ['第 ' + run.order + ' 步'];
      const d = fmtMs(r.duration_ms);
      if (d) head.push('⏱ ' + d);
      if (r.relation_type) head.push('→ ' + esc(r.relation_type));
      const err = r.error_msg || r.error || '';
      return '<div class="fv-tip-run">' +
        '<div class="fv-tip-head"><span>' + head.join(' · ') + '</span></div>' +
        (err ? '<div class="fv-tip-err">错误：' + esc(err) + '</div>' : '') +
        tipSection('参数', r.arguments) + tipSection('返回值', r.result) +
        '</div>';
    });
    // 节点名只在浮层顶部写一次，每次执行只列步数、耗时和走向
    const first = runs.length ? runs[0].log : null;
    const name = first && first.node_name ? '<div class="fv-tip-title">' + esc(first.node_name) + '</div>' : '';
    return tipPagerHTML(cur, pages, runs.length) + name + parts.join('');
  }
  function renderTipPage(page) {
    const tip = $('fv-tip');
    if (!tip || !tipState.info) return;
    const pages = Math.max(1, Math.ceil((tipState.info.runs || []).length / TIP_PAGE_SIZE));
    tipState.page = Math.min(Math.max(1, page), pages);
    tip.innerHTML = tipHTML(tipState.info, tipState.page);
    tip.scrollTop = 0;
  }
  function placeTip(tip, g) {
    const rect = g.getBoundingClientRect();
    const tw = tip.offsetWidth;
    const th = tip.offsetHeight;
    const vw = window.innerWidth;
    const vh = window.innerHeight;
    let left = rect.right + 8;
    if (left + tw > vw - 8) left = rect.left - tw - 8;
    if (left < 8) left = Math.max(8, Math.min(vw - tw - 8, rect.left));
    let top = rect.top;
    if (top + th > vh - 8) top = vh - th - 8;
    if (top < 8) top = 8;
    tip.style.left = left + 'px';
    tip.style.top = top + 'px';
  }
  function hideTip() {
    clearTimeout(tipHideTimer);
    const tip = $('fv-tip');
    if (tip) tip.style.display = 'none';
  }
  function bindNodeTip(g, info) {
    const tip = $('fv-tip');
    if (!tip || !info || !(info.runs || []).length) return;
    g.style.cursor = 'help';
    g.addEventListener('mouseenter', () => {
      clearTimeout(tipHideTimer);
      tipState = { info: info, page: 1 };
      renderTipPage(1);
      tip.style.display = 'block';
      placeTip(tip, g);
    });
    g.addEventListener('mouseleave', () => {
      clearTimeout(tipHideTimer);
      tipHideTimer = setTimeout(hideTip, 200);
    });
  }
  function initTip() {
    const tip = $('fv-tip');
    if (!tip) return;
    // 鼠标移进浮层时保持显示，便于滚动查看较长的参数/返回值
    tip.addEventListener('mouseenter', () => clearTimeout(tipHideTimer));
    tip.addEventListener('mouseleave', () => { tipHideTimer = setTimeout(hideTip, 200); });
    // 执行次数超过一页时，在浮层内翻页查看该节点后续的日志
    tip.addEventListener('click', e => {
      const btn = e.target.closest('[data-tip-page]');
      if (!btn || btn.disabled) return;
      renderTipPage(Number(btn.getAttribute('data-tip-page')));
    });
    $('fv-stage').addEventListener('scroll', hideTip);
  }

  // ---------- 缩放与拖拽 ----------
  function applyScale() {
    const svg = document.querySelector('#fv-graph svg');
    if (!svg || !baseSize) return;
    svg.style.width = Math.round(baseSize.w * scale) + 'px';
    svg.style.height = Math.round(baseSize.h * scale) + 'px';
    $('fv-zoom-label').textContent = Math.round(scale * 100) + '%';
  }
  // whole=true：整张图都放进窗口（"适应"按钮）；否则只按宽度适配（初始默认，长流程纵向滚动查看，保证文字清晰）
  function fitScale(whole) {
    const stage = $('fv-stage');
    if (!baseSize) return;
    const sw = (stage.clientWidth - 32) / baseSize.w;
    const sh = (stage.clientHeight - 32) / baseSize.h;
    scale = Math.max(0.2, Math.min(1, sw, whole ? sh : Infinity));
    applyScale();
  }
  function initControls() {
    $('fv-zoom').addEventListener('click', e => {
      const btn = e.target.closest('button[data-zoom]');
      if (!btn) return;
      const v = btn.getAttribute('data-zoom');
      if (v === 'fit') fitScale(true);
      else { scale = Math.max(0.2, Math.min(3, scale + Number(v))); applyScale(); }
    });
    const stage = $('fv-stage');
    let drag = null;
    stage.addEventListener('mousedown', e => {
      if (e.button !== 0) return;
      drag = { x: e.clientX, y: e.clientY, l: stage.scrollLeft, t: stage.scrollTop };
      stage.classList.add('panning');
    });
    window.addEventListener('mousemove', e => {
      if (!drag) return;
      stage.scrollLeft = drag.l - (e.clientX - drag.x);
      stage.scrollTop = drag.t - (e.clientY - drag.y);
    });
    window.addEventListener('mouseup', () => { drag = null; stage.classList.remove('panning'); });
  }

  function renderInfo(chain, trace, logsCount, totalMs, startText) {
    const parts = ['<b>' + esc(chain.name || chain.chain_id) + '</b>', esc(chain.chain_id)];
    if (chain.version_text) parts.push(esc(chain.version_text));
    if (traceId) {
      parts.push('traceId: ' + esc(traceId));
      if (!trace) parts.push('执行路径查询中…');
      else if (!logsCount) parts.push('<span class="err">该 traceId 在当前' + (subChainId ? '子链' : '根链') + '下没有节点日志</span>');
      else if (!trace.steps.length) parts.push('<span class="err">查到日志，但节点都不在当前图中</span>');
      else {
        const errCount = Object.values(trace.nodes).filter(n => n.error).length;
        const startPart = startText ? '，执行时间 ' + esc(startText) : '';
        const totalText = totalMs >= 0 ? '，总耗时 ' + fmtMs(totalMs) : '';
        parts.push('执行 ' + trace.steps.length + ' 步' + startPart + totalText + (errCount ? '，<span class="err">' + errCount + ' 个节点报错</span>' : ''));
      }
    }
    const info = $('fv-info');
    info.innerHTML = parts.join(' · ');
    info.title = info.textContent;
  }

  // 取画图数据：带分享 token 时一次取齐（免登录），否则按登录态分别请求
  async function loadData() {
    if (shareToken) {
      const q = new URLSearchParams({ share: shareToken });
      if (traceId) q.set('trace_id', traceId);
      if (subChainId) q.set('sub_chain_id', subChainId);
      const res = await fetch('/api/flow-view/shared?' + q.toString(), { credentials: 'omit' });
      let data = null;
      try { data = await res.json(); } catch (e) { data = null; }
      if (!res.ok) {
        const err = new Error((data && data.error) || res.statusText);
        err.status = res.status;
        err.share = true;
        throw err;
      }
      // 以接口实际查询的 trace 为准：按单次执行分享的 token 绑定了 trace，地址里改了也不生效
      traceId = data.trace_id || '';
      return { chain: data.chain, nodeDefs: data.nodes || [], subChains: data.sub_chains || [], logsPromise: Promise.resolve(data.logs || []) };
    }
    const q = new URLSearchParams();
    if (chainId) q.set('chain_id', chainId);
    if (subChainId) q.set('sub_chain_id', subChainId);
    if (traceId) q.set('trace_id', traceId);
    const [chain, nodeDefs] = await Promise.all([
      api('/api/flow-view/chain?' + q.toString()),
      api('/api/nodes'),
    ]);
    // 用到子链时再取子链列表，按大类给子链配色
    const subChains = splitIds(chain.sub_chain_ids).length ? await api('/api/sub-chains') : [];
    return { chain: chain, nodeDefs: nodeDefs, subChains: subChains, logsPromise: null };
  }

  // ---------- 显示图片：把当前页面内容截成 PNG ----------
  // 完整流程图（不受缩放和滚动影响）加顶部信息栏，克隆后放进 SVG 的 foreignObject，再画到 canvas 上
  async function capturePNG() {
    const pad = 32; // #fv-graph 左右内边距之和
    const box = document.createElement('div');
    box.style.cssText = 'position:absolute;left:-99999px;background:#fff;color:#1a1a2e;width:' + (Math.max(640, Math.ceil(baseSize.w)) + pad) + 'px';
    box.style.fontFamily = getComputedStyle(document.body).fontFamily;
    box.appendChild(document.querySelector('head style').cloneNode(true));
    const info = $('fv-info').cloneNode(true);
    info.style.cssText = 'white-space:normal;word-break:break-all;padding:12px 16px;font-size:14px;line-height:1.5;border-bottom:1px solid #f0f0f0';
    box.appendChild(info);
    const graph = $('fv-graph').cloneNode(true);
    graph.style.display = 'block';
    const svg = graph.querySelector('svg');
    svg.style.width = baseSize.w + 'px';
    svg.style.height = baseSize.h + 'px';
    box.appendChild(graph);
    document.body.appendChild(box);
    const w = box.offsetWidth;
    const h = box.offsetHeight;
    box.remove();
    box.style.position = 'static';

    const img = new Image();
    // 用 data 地址而不是 blob 地址：Chrome 会把 blob 里带 foreignObject 的 SVG 视为跨域，画布无法导出
    img.src = 'data:image/svg+xml;charset=utf-8,' + encodeURIComponent(
      '<svg xmlns="http://www.w3.org/2000/svg" width="' + w + '" height="' + h + '"><foreignObject width="100%" height="100%">' +
      new XMLSerializer().serializeToString(box) + '</foreignObject></svg>');
    await img.decode();
    // 默认 2 倍清晰度；浏览器画布单边上限约 16384px，特别大的图按上限缩小
    const ratio = Math.min(2, 16000 / Math.max(w, h));
    const canvas = document.createElement('canvas');
    canvas.width = Math.round(w * ratio);
    canvas.height = Math.round(h * ratio);
    canvas.getContext('2d').drawImage(img, 0, 0, canvas.width, canvas.height);
    const blob = await new Promise(resolve => canvas.toBlob(resolve, 'image/png'));
    if (!blob) throw new Error('canvas toBlob failed');
    return blob;
  }

  // 「显示图片」：点击时截当前页面；浏览器不支持截图时打开 href 指向的后端图片。
  // 后端图片接口凭分享 token 鉴权，只在分享模式下显示；trace 以接口实际查询的为准
  function showImageLink() {
    const btn = $('fv-img-btn');
    if (!btn || !shareToken) return;
    const q = new URLSearchParams({ share: shareToken });
    if (traceId) q.set('trace_id', traceId);
    if (subChainId) q.set('sub_chain_id', subChainId);
    btn.href = '/api/flow-view/image?' + q.toString();
    btn.style.display = '';
    btn.addEventListener('click', async e => {
      if (e.ctrlKey || e.metaKey || e.shiftKey) return;
      // 截图是异步的，新窗口要在点击时就打开，否则会被浏览器拦截
      const win = window.open('', '_blank');
      if (!win) return;
      e.preventDefault();
      win.document.title = '流程图图片';
      win.document.body.textContent = '图片生成中…';
      try {
        win.location.replace(URL.createObjectURL(await capturePNG()));
      } catch (err) {
        console.warn('页面截图失败，改用后端图片', err);
        win.location.replace(btn.href);
      }
    });
  }

  async function main() {
    if (!shareToken && (!project || (!chainId && !subChainId))) {
      showMsg('缺少参数：请在地址中带上 project 和 chain_id，例如 /flow-view?project=xxx&chain_id=R000001&trace_id=xxx');
      return;
    }
    if (typeof mermaid === 'undefined') { showMsg('流程图组件（mermaid）加载失败，请检查网络'); return; }
    mermaid.initialize({ startOnLoad: false, theme: 'default', securityLevel: 'loose',
      flowchart: { useMaxWidth: false, htmlLabels: true, curve: 'basis' } });
    initControls();
    initTip();
    try {
      const data = await loadData();
      const chain = data.chain;
      if (!chain) { showMsg(subChainId ? '未找到子链：' + esc(subChainId) : '未找到根链：' + esc(chainId)); return; }
      // 先取执行记录算出路径，再画图：耗时要写进节点标签
      const rawLogs = await (data.logsPromise || (traceId ? fetchTraceLogs() : Promise.resolve([])));
      const logs = sortTraceLogs(rawLogs);
      const graph = chainGraph(chain);
      const trace = buildTracePath(logs, graph.graphIds, graph.conns);
      const built = buildMermaid(chain, data.nodeDefs, data.subChains, trace);
      const { svg } = await mermaid.render('fv-mermaid-' + Date.now(), built.syntax);
      $('fv-graph').innerHTML = svg;
      const svgEl = document.querySelector('#fv-graph svg');
      const vb = svgEl && svgEl.viewBox && svgEl.viewBox.baseVal;
      baseSize = vb && vb.width ? { w: vb.width, h: vb.height } : { w: svgEl.getBBox().width, h: svgEl.getBBox().height };
      $('fv-bar').classList.remove('hidden');
      $('fv-zoom').style.display = '';
      fitScale();
      showMsg('');
      applyTraceHighlight(trace);
      renderInfo(chain, trace, logs.length, traceTotalMs(rawLogs, trace), traceStartText(logs));
      showImageLink();
    } catch (e) {
      if (e.share) {
        showMsg('无法查看：' + esc(e.message) + '，请联系分享人重新生成链接');
      } else if (e.status === 401) {
        showMsg('未登录或会话已过期，请先<a href="/" target="_blank" rel="noopener">登录流程管理中心</a>后刷新本页');
      } else {
        showMsg('加载失败：' + esc(e.message));
      }
    }
  }

  const ready = main();
  // 供截图服务的无头浏览器调用（workflow/flowshot）：等流程图画完再截图，返回 PNG 的 data 地址
  window.flowViewCapture = async () => {
    await ready;
    if (!baseSize) throw new Error($('fv-msg').textContent || '流程图未画出');
    const blob = await capturePNG();
    return new Promise((resolve, reject) => {
      const reader = new FileReader();
      reader.onload = () => resolve(reader.result);
      reader.onerror = () => reject(reader.error);
      reader.readAsDataURL(blob);
    });
  };
})();
