'use strict';
const $ = id => document.getElementById(id);
const LOADER = {vanilla: 'без модов', fabric: 'Fabric', forge: 'Forge', neoforge: 'NeoForge'};
let S = null, sel = null, tab = 'game', next = 0, creating = false, tick = 0, taskWas = false, lastErr = '';

function h(tag, props, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
    else if (k in e && k !== 'list') e[k] = v;
    else e.setAttribute(k, v);
  }
  e.append(...kids.flat().filter(x => x !== null && x !== undefined && x !== false));
  return e;
}
let toastT;
function toast(t, bad) {
  $('toast').textContent = t; $('toast').className = 'on' + (bad ? ' bad' : '');
  clearTimeout(toastT); toastT = setTimeout(() => $('toast').className = '', bad ? 7000 : 2500);
}
async function api(path, data) {
  const o = {headers: {'X-Pechka': '1'}};
  if (data !== undefined) { o.method = 'POST'; o.body = data instanceof FormData ? data : JSON.stringify(data || {}); }
  const r = await fetch('/api/' + path, o);
  const j = await r.json().catch(() => ({error: 'Печка не ответила'}));
  if (!r.ok) throw Error(j.error || 'ошибка');
  return j;
}
const act = f => async (...a) => { try { await f(...a); } catch (e) { toast(up(e.message), true); } };
const up = s => s.charAt(0).toUpperCase() + s.slice(1);
const mb = n => n > 1e9 ? (n / 2 ** 30).toFixed(1) + ' ГБ' : (n / 2 ** 20).toFixed(1) + ' МБ';
function plural(n, a, b, c) { const d = n % 10, t = n % 100; return n + ' ' + (d === 1 && t !== 11 ? a : d > 1 && d < 5 && (t < 12 || t > 14) ? b : c); }
async function copy(t) {
  try { await navigator.clipboard.writeText(t); }
  catch { const x = h('textarea', {value: t}); document.body.append(x); x.select(); document.execCommand('copy'); x.remove(); }
  toast('Скопировано');
}
const cur = () => S && S.servers.find(s => s.id === sel);
const live = () => S && S.cur === sel && S.state > 0;

// ---- Опрос состояния ----
async function poll() {
  try {
    const n = await api('state?since=' + next);
    const first = !S; S = n;
    const lost = sel && !cur();
    if (!cur()) sel = S.cur || (S.servers.length ? S.servers[S.servers.length - 1].id : null);
    if (first || lost) { if (lost) tab = 'game'; creating = lost && !first ? true : !S.servers.length; render(); }
    if (n.reset && $('con')) $('con').replaceChildren();
    logs(n.log, n.reset); next = n.next;
    paint();
  } catch { $('status').textContent = 'Печка закрыта'; $('substatus').textContent = 'Запусти Pechka.exe снова'; $('go').disabled = true; $('stove').dataset.state = 0; }
  setTimeout(poll, document.hidden ? 4000 : 1000);
}
let buf = [];
function line(t) {
  const c = /\/(ERROR|FATAL)\]|^(Caused by|\tat |java\.)|Exception/.test(t) ? 'e' : /\/WARN\]/.test(t) ? 'w' : t.startsWith('> ') || t.startsWith('— ') ? 'me' : '';
  return h('div', {className: c}, t);
}
function logs(ls, reset) {
  if (reset) buf = [];
  if (!ls.length) return;
  buf = buf.concat(ls).slice(-1500);
  const c = $('con'); if (!c) return;
  const stick = c.scrollHeight - c.scrollTop - c.clientHeight < 40;
  c.append(...ls.map(line));
  while (c.childElementCount > 1500) c.firstChild.remove();
  if (stick) c.scrollTop = c.scrollHeight;
}

function paint() {
  const on = S.state, mine = live(), s = cur(), t = S.task;
  $('stove').dataset.state = on;
  const who = S.servers.find(x => x.id === S.cur);
  $('status').textContent = ['Печка холодная', 'Разгорается…', 'Печка горит', 'Гаснет…'][on];
  $('substatus').textContent = on === 2 ? plural(S.players.length, 'игрок', 'игрока', 'игроков') + ' на сервере' : on === 1 ? 'Первый запуск с модами бывает долгим' : on === 3 ? 'Сохраняю мир' : s && !creating ? s.name : '';
  const go = $('go');
  go.textContent = on && who && !mine ? 'Остановить «' + who.name + '»' : on ? 'Остановить сервер' : 'Запустить сервер';
  go.disabled = on === 3 || (on === 1 && t.active) || (!on && (!s || creating || t.active));

  $('task').hidden = !t.active;
  $('taskt').textContent = t.title;
  $('taskb').className = t.pct < 0 ? 'wait' : ''; $('taskb').style.width = t.pct < 0 ? '' : t.pct + '%';
  if (taskWas && !t.active && !creating && (tab === 'mods' || tab === 'world')) render();
  taskWas = t.active;

  const al = [];
  if (S.open) al.push(['Проверка лицензии и белый список выключены: зайти может кто угодно и под любым ником. Включи белый список в «Настройках».', 1]);
  if (S.pathWarn) al.push([S.pathWarn]);
  if (t.error && !t.active) al.push([up(t.error), 1]);
  if (S.hint) al.push([S.hint, 1]);
  for (const n of S.notes) al.push([n]);
  if (on && S.boreErr && !S.bore) al.push(['Постоянный адрес: ' + S.boreErr + '. Печка пробует снова сама.']);
  const key = JSON.stringify(al);
  if (key !== lastErr) { lastErr = key; $('alerts').replaceChildren(...al.map(([x, b]) => h('div', {className: 'note' + (b ? ' bad' : '')}, x))); }

  servers(); tabs(); knocks();
  if (!creating && s) { if (tab === 'game') addrs(); if (tab === 'players') online(); }
}
let knKey = '';
function knocks() {
  const k = JSON.stringify(S.knocks); if (k === knKey) return; knKey = k;
  const say = (n, d) => act(async () => { await api(`s/${S.cur}/player`, {name: n, do: d}); if (d === 'white') toast(n + ' в списке, пусть заходит ещё раз'); });
  $('knocks').replaceChildren(...S.knocks.map(n => h('div', {className: 'knock'}, h('b', {}, n + ' хочет зайти'), h('button', {className: 'btn sm main', onclick: say(n, 'white')}, 'Пустить'), h('button', {className: 'btn sm', onclick: say(n, 'ignore')}, 'Не пускать'))));
}
let srvKey = '';
function servers() {
  const k = JSON.stringify([S.servers.map(s => [s.id, s.name, s.mc, s.loader]), sel, creating, S.cur]);
  if (k === srvKey) return; srvKey = k;
  $('servers').replaceChildren(...S.servers.map(s => h('button', {'aria-current': String(!creating && s.id === sel), onclick: () => { sel = s.id; creating = false; render(); paint(); }},
    s.name, h('small', {}, s.mc + ' · ' + LOADER[s.loader] + (S.cur === s.id ? ' · запущен' : '')))),
    h('button', {className: 'add', onclick: () => { creating = true; render(); paint(); }}, 'Новый сервер'));
}
const TABS = {game: 'Игра', mods: 'Моды', players: 'Игроки', world: 'Мир', settings: 'Настройки'};
let tabKey = '';
function tabs() {
  const k = tab + creating + sel; if (k === tabKey) return; tabKey = k;
  $('tabs').hidden = creating || !sel;
  $('tabs').replaceChildren(...Object.entries(TABS).map(([id, n]) => h('button', {role: 'tab', 'aria-selected': String(id === tab), onclick: () => { tab = id; render(); paint(); }}, n)));
}
function render() {
  const v = $('view'); addrKey = plKey = '';
  if (creating || !sel) return create(v);
  ({game, mods, players, world, settings})[tab](v);
}

// ---- Игра ----
function game(v) {
  const inp = h('input', {type: 'text', placeholder: 'Команда, например: time set day', 'aria-label': 'Команда серверу', autocomplete: 'off'});
  v.replaceChildren(h('div', {id: 'addr'}), h('h2', {}, 'Консоль'), h('div', {className: 'con', id: 'con', tabIndex: 0}, buf.map(line)),
    h('form', {className: 'cmd', onsubmit: act(async e => { e.preventDefault(); if (inp.value.trim()) { await api(`s/${sel}/cmd`, {cmd: inp.value}); inp.value = ''; } })}, inp, h('button', {className: 'btn main'}, 'Отправить')));
  $('con').scrollTop = 1e9;
}
let addrKey = '';
function addrs() {
  const box = $('addr'); if (!box) return;
  const s = cur(), port = S.port === 25565 ? '' : ':' + S.port;
  const k = JSON.stringify([live(), S.state, S.e4mc, S.bore, S.page, S.port, S.ips, sel]);
  if (k === addrKey) return; addrKey = k;
  if (!live()) {
    box.replaceChildren(h('h2', {}, s.name), h('p', {}, `Minecraft ${s.mc}, ${LOADER[s.loader]}. Запусти сервер, и здесь появится адрес для друга. Роутер настраивать не нужно.`));
    return;
  }
  const rows = [], modded = s.loader !== 'vanilla';
  if (S.e4mc) rows.push([S.e4mc, 'Быстрый: идёт через ближайший узел, меняется при каждом запуске']);
  if (S.bore) rows.push([S.bore, 'Постоянный: Печка старается сохранить его даже после перезапуска, но пинг выше']);
  const best = rows[0] && rows[0][0];
  for (const i of S.ips || []) rows.push([i.ip + port, i.name === 'домашняя сеть' ? 'Если друг сидит на том же вайфае' : i.name + ': если он включён у вас обоих']);
  rows.push(['localhost' + port, 'Для тебя, на этом компьютере']);
  const msg = [`Заходи ко мне в Minecraft ${s.mc}` + (modded ? ` (${LOADER[s.loader]} ${s.loaderVer})` : ''), 'Адрес: ' + best, S.e4mc && S.bore ? 'Запасной адрес: ' + S.bore : '', S.page && modded ? 'Моды и что куда ставить: ' + S.page : ''].filter(Boolean).join('\n');
  const wait = S.state === 1;
  box.replaceChildren(h('h2', {}, wait ? 'Мир ещё загружается' : 'Адрес для друга'),
    h('div', {}, rows.map(([a, d], i) => h('div', {className: 'addr' + (i === 0 && best ? ' big' : '')}, h('b', {}, a), h('span', {}, d), h('button', {className: 'btn sm', onclick: () => copy(a)}, 'Копировать')))),
    h('div', {className: 'row', style: 'margin-top:14px'},
      h('button', {className: 'btn main', disabled: !best, onclick: () => copy(msg)}, 'Скопировать приглашение'),
      S.page && modded && h('a', {href: S.page, target: '_blank', rel: 'noreferrer'}, 'Посмотреть страницу друга')),
    h('p', {className: 'dim', style: 'margin-top:10px'}, 'Когда новый игрок попробует зайти, здесь появится кнопка «Пустить». Нажми её, и пусть он зайдёт ещё раз. Себя тоже нужно пустить один раз.'),
    modded && h('p', {className: 'dim'}, 'У друга должны стоять те же моды. В приглашении есть ссылка, где он скачает их прямо с твоего компьютера.'));
}

// ---- Моды ----
function dropzone(text, accept, multi, on) {
  const inp = h('input', {type: 'file', accept, multiple: multi, onchange: () => { on([...inp.files]); inp.value = ''; }});
  return h('label', {className: 'drop', ondragover: e => { e.preventDefault(); e.currentTarget.classList.add('on'); }, ondragleave: e => e.currentTarget.classList.remove('on'),
    ondrop: e => { e.preventDefault(); e.currentTarget.classList.remove('on'); on([...e.dataTransfer.files]); }}, inp, text);
}
const form = f => { const d = new FormData(); d.append('file', f, f.name); return d; };
function mods(v) {
  const s = cur(), id = sel;
  if (s.loader === 'vanilla') return v.replaceChildren(h('h2', {}, 'Это сервер без модов'), h('p', {}, 'Чтобы играть с модами, создай новый сервер и выбери Fabric, Forge или NeoForge.'));
  const list = h('div', {}), found = h('div', {});
  const q = h('input', {type: 'search', placeholder: 'Например: Simple Voice Chat', 'aria-label': 'Поиск модов', style: 'flex:1'});
  const load = act(async () => {
    const ms = await api(`s/${id}/mods`);
    if (id !== sel) return;
    const set = act(async (file, side) => { await api(`s/${id}/mod`, {file, side}); await load(); });
    list.replaceChildren(ms.length ? h('div', {className: 'list'}, ms.map(m => h('div', {className: 'item' + (m.off ? ' off' : '')},
      h('div', {}, h('b', {}, m.name), ' ', h('span', {className: 'dim'}, m.version), h('small', {}, m.file + ' · ' + mb(m.size)), m.warn && !m.off && h('small', {className: 'warn'}, up(m.warn))),
      h('select', {'aria-label': 'Где работает ' + m.name, onchange: e => set(m.file, e.target.value)},
        [['both', 'У всех'], ['client', 'Только у игроков'], ['server', 'Только на сервере'], ['off', 'Выключен']].map(([k, n]) => h('option', {value: k, selected: k === (m.off ? 'off' : m.side)}, n))),
      h('button', {className: 'btn sm bad', onclick: () => confirm('Удалить ' + m.name + '?') && set(m.file, 'delete')}, 'Удалить')))) : h('p', {className: 'dim'}, 'Пока пусто.'));
  });
  const send = act(async files => {
    for (const f of files) { const m = await api(`s/${id}/mods`, form(f)); toast(m.warn ? m.name + ': ' + m.warn : 'Добавлен ' + m.name, !!m.warn); }
    await load();
  });
  v.replaceChildren(live() && h('div', {className: 'note', style: 'margin:0 0 16px'}, 'Моды можно менять, когда сервер остановлен.') || '',
    dropzone('Перетащи сюда свои моды (.jar) или нажми, чтобы выбрать', '.jar', true, send), list,
    h('h2', {}, 'Найти мод'), h('p', {className: 'dim'}, `Каталог Modrinth, сразу под ${LOADER[s.loader]} ${s.mc}. Нужные зависимости ставятся сами.`),
    h('form', {className: 'row', style: 'margin-bottom:14px', onsubmit: act(async e => {
      e.preventDefault(); found.replaceChildren(h('p', {className: 'dim'}, 'Ищу…'));
      try {
        const r = await api(`s/${id}/search?q=` + encodeURIComponent(q.value)) || [];
        found.replaceChildren(r.length ? h('div', {className: 'list'}, r.map(m => h('div', {className: 'item'}, m.icon_url && h('img', {src: m.icon_url, alt: ''}),
          h('div', {}, h('b', {}, m.title), h('small', {}, m.description)),
          h('button', {className: 'btn sm', onclick: act(async () => { await api(`s/${id}/get`, {project: m.project_id}); toast('Ставлю ' + m.title); })}, 'Установить')))) : h('p', {}, 'Под эту версию ничего не нашлось.'));
      } catch (x) { found.replaceChildren(); throw x; }
    })}, q, h('button', {className: 'btn main'}, 'Найти')), found,
    h('h2', {}, 'Передать моды другу'), h('p', {}, 'Пока сервер запущен, друг качает их сам по ссылке из приглашения. Если ссылка не открылась, скачай файл и отправь его в Telegram.'),
    h('div', {className: 'row'}, h('a', {className: 'btn', href: `/api/s/${id}/pack/mods.zip`, style: 'text-decoration:none'}, 'mods.zip для обычного лаунчера'), h('a', {className: 'btn', href: `/api/s/${id}/pack/pack.mrpack`, style: 'text-decoration:none'}, '.mrpack для Prism и Modrinth App')));
  load();
}

// ---- Игроки ----
function players(v) {
  const n = h('input', {type: 'text', placeholder: 'Ник', 'aria-label': 'Ник игрока'});
  const b = (t, d, c) => h('button', {type: 'button', className: 'btn ' + (c || ''), onclick: () => player(n.value.trim(), d)}, t);
  v.replaceChildren(h('h2', {}, 'Сейчас на сервере'), h('div', {id: 'pl'}), h('h2', {}, 'По нику'), h('p', {className: 'dim'}, 'Работает, пока сервер запущен. Белый список включается в «Настройках».'),
    h('div', {className: 'row'}, n, b('Сделать админом', 'op'), b('Снять админа', 'deop'), b('В белый список', 'white'), b('Убрать из списка', 'unwhite'), b('Забанить', 'ban', 'bad'), b('Разбанить', 'pardon')));
}
const player = act(async (name, d) => { await api(`s/${sel}/player`, {name, do: d}); toast('Отправлено серверу'); });
let plKey = '';
function online() {
  const box = $('pl'); if (!box) return;
  const p = live() ? S.players : [], k = JSON.stringify([p, live()]); if (k === plKey) return; plKey = k;
  box.replaceChildren(p.length ? h('div', {className: 'list'}, p.map(x => h('div', {className: 'item'}, h('div', {}, h('b', {}, x)),
    h('button', {className: 'btn sm', onclick: () => player(x, 'op')}, 'Сделать админом'), h('button', {className: 'btn sm', onclick: () => player(x, 'kick')}, 'Выгнать'), h('button', {className: 'btn sm bad', onclick: () => player(x, 'ban')}, 'Забанить')))) :
    h('p', {className: 'dim'}, live() ? 'Никого нет. Отправь другу адрес из вкладки «Игра».' : 'Сервер не запущен.'));
}

// ---- Мир ----
function world(v) {
  const id = sel, list = h('div', {});
  act(async () => {
    const bs = await api(`s/${id}/backups`);
    list.replaceChildren(bs.length ? h('div', {className: 'list'}, bs.map(b => h('div', {className: 'item'}, h('div', {}, h('b', {}, new Date(b.time).toLocaleString('ru')), h('small', {}, (b.file.includes('auto') ? 'Автоматическая' : b.file.includes('before') ? 'Перед заменой мира' : 'Ручная') + ' · ' + mb(b.size))),
      h('button', {className: 'btn sm', onclick: act(async () => { if (confirm('Вернуть мир из этой копии? Нынешний мир тоже сохранится в копиях.')) await api(`s/${id}/restore`, {file: b.file}); })}, 'Вернуть')))) : h('p', {className: 'dim'}, 'Копий пока нет.'));
  })();
  v.replaceChildren(h('h2', {}, 'Копии мира'), h('p', {}, 'Печка сама делает копию перед каждым запуском и раз в час, пока кто-то играет. Хранятся восемь последних.'), list,
    h('div', {className: 'row', style: 'margin-top:14px'}, h('button', {className: 'btn main', onclick: act(() => api(`s/${id}/backup`, {}))}, 'Сделать копию сейчас'), h('button', {className: 'btn', onclick: act(() => api(`s/${id}/open`, {}))}, 'Открыть папку сервера')),
    h('h2', {}, 'Поставить свой мир'), h('p', {}, 'Одиночный мир лежит в папке .minecraft/saves. Упакуй его папку в zip и отдай сюда.'),
    dropzone('Перетащи zip с миром или нажми, чтобы выбрать', '.zip', false, act(async f => { if (f[0]) { toast('Загружаю мир'); await api(`s/${id}/world`, form(f[0])); } })));
}

// ---- Настройки ----
const settings = act(async v => {
  const id = sel, {props: p, server: s} = await api(`s/${id}/settings`); if (id !== sel || tab !== 'settings') return;
  const F = {}, num = (k, t, d, min, max, val) => h('label', {}, t, F[k] = h('input', {type: 'number', min, max, value: val ?? p[k] ?? ''}), d && h('small', {}, d));
  const txt = (k, t, d, val) => h('label', {}, t, F[k] = h('input', {type: 'text', value: val ?? p[k] ?? ''}), d && h('small', {}, d));
  const pick = (k, t, o) => h('label', {}, t, F[k] = h('select', {}, o.map(([x, n]) => h('option', {value: x, selected: p[k] === x}, n))));
  const chk = (k, t, d, val) => h('label', {className: 'chk'}, F[k] = h('input', {type: 'checkbox', checked: val ?? p[k] === 'true'}), h('span', {}, t, d && h('small', {}, d)));
  const save = h('button', {className: 'btn main', disabled: live()}, 'Сохранить');
  v.replaceChildren(live() ? h('div', {className: 'note', style: 'margin:0 0 16px'}, 'Настройки можно менять, когда сервер остановлен.') : '',
    h('form', {onsubmit: act(async e => {
      e.preventDefault(); const out = {};
      for (const [k, x] of Object.entries(F)) if (k[0] !== '_') out[k] = x.type === 'checkbox' ? String(x.checked) : x.value;
      await api(`s/${id}/settings`, {props: out, name: F._name.value, admin: F._admin.value, ram: +F._ram.value, useBore: F._bore.checked, useE4mc: F._e4.checked, autoBackup: F._ab.checked, autoStart: F._as.checked});
      toast('Сохранено');
    })}, h('h2', {}, 'Сервер'),
      h('div', {className: 'form'}, txt('_name', 'Название', '', s.name), txt('_admin', 'Твой ник', 'Станет админом при запуске, если включена проверка лицензии', s.admin),
        num('_ram', 'Память, МБ', `Всего на компьютере ${S.ram}. Оставь хотя бы половину игре и Windows.`, 1024, S.ram, s.ram), txt('motd', 'Подпись в списке серверов')),
      h('h2', {}, 'Игра'),
      h('div', {className: 'form'}, pick('difficulty', 'Сложность', [['peaceful', 'Мирная'], ['easy', 'Лёгкая'], ['normal', 'Нормальная'], ['hard', 'Сложная']]), pick('gamemode', 'Режим', [['survival', 'Выживание'], ['creative', 'Творчество'], ['adventure', 'Приключение']]),
        num('max-players', 'Мест', '', 1, 100), num('view-distance', 'Дальность прорисовки', 'Чем меньше, тем легче компьютеру', 3, 32), num('simulation-distance', 'Дальность, где живут мобы', '', 3, 32), txt('level-seed', 'Сид мира', 'Действует только на новый мир')),
      chk('pvp', 'Игроки могут бить друг друга'), chk('hardcore', 'Хардкор'), chk('allow-flight', 'Не выгонять за полёт', 'Нужно многим модам: без этого сервер принимает их движения за чит'), chk('enable-command-block', 'Командные блоки'),
      h('h2', {}, 'Кто может зайти'),
      chk('online-mode', 'Проверять лицензию', 'Выключи, если у кого-то игра без лицензии. Тогда любой, кто узнает адрес, сможет зайти под чужим ником, поэтому не раздавай права админа и не выкладывай адрес.'), chk('white-list', 'Пускать только по белому списку', 'Новых игроков ты пускаешь кнопкой, когда они стучатся. Лучше не выключать.'),
      h('h2', {}, 'Как друг подключается'),
      chk('_bore', 'Постоянный адрес', 'Туннель bore.pub. Через него друг ещё и качает моды.', s.useBore), chk('_e4', 'Быстрый адрес', 'Мод e4mc, для Fabric, NeoForge и Forge до 1.20.4. Если поставить его и другу, игра может пойти напрямую.', s.useE4mc),
      h('h2', {}, 'Защита от падений'), chk('_as', 'Поднимать сервер, если он упал', 'До трёх раз за 15 минут', s.autoRestart), chk('_ab', 'Копировать мир', 'Перед запуском и раз в час во время игры', s.autoBackup),
      h('div', {style: 'margin-top:18px'}, save)),
    h('h2', {}, 'Удалить сервер'), h('p', {}, 'Пропадут мир, моды и все копии.'),
    h('button', {className: 'btn bad', disabled: live(), onclick: act(async () => { const n = prompt('Чтобы удалить навсегда, напиши название сервера: ' + s.name); if (n === null) return; await api(`s/${id}/delete`, {name: n.trim()}); sel = null; tab = 'game'; next = 0; tabKey = ''; S = null; toast('Сервер удалён'); })}, 'Удалить навсегда'));
});

// ---- Новый сервер ----
let versions = null;
async function create(v) {
  let mod = null, loader = 'fabric';
  const F = {}, sels = h('select', {'aria-label': 'Версия Minecraft'}, h('option', {}, 'Загружаю список…'));
  const ver = h('div', {}), lp = h('fieldset', {className: 'pick'});
  const drawL = () => lp.replaceChildren(h('legend', {}, 'Загрузчик модов'), ...[['fabric', 'Fabric', 'Лёгкий, хорош для слабых компьютеров'], ['forge', 'Forge', 'Много старых и больших модов'], ['neoforge', 'NeoForge', 'Новые большие моды, с 1.20.2'], ['vanilla', 'Без модов', 'Обычный Minecraft']]
    .map(([k, n, d]) => h('label', {}, h('input', {type: 'radio', name: 'l', value: k, checked: k === loader, onchange: () => loader = k}), h('b', {}, n), h('small', {}, d))));
  drawL();
  const got = act(async files => {
    if (!files[0]) return;
    const m = await api('inspect', form(files[0]));
    if (!m.loaders.length) throw Error('внутри этого файла нет описания мода');
    mod = files; loader = m.loaders[0]; drawL();
    if (m.mcv && [...sels.options].some(o => o.value === m.mcv)) sels.value = m.mcv;
    if (!F.name.value) F.name.value = m.name;
    ver.replaceChildren(h('div', {className: 'note', style: 'margin:0 0 16px'}, `${m.name}: ${LOADER[loader]}` + (m.mcv ? `, Minecraft ${m.mc}. Версию я выбрал, проверь её ниже.` : '. Версию Minecraft мод не указал, выбери её сам.')));
  });
  F.name = h('input', {type: 'text', maxLength: 40, required: true, placeholder: 'Например: Ночь с Крампусом'});
  F.admin = h('input', {type: 'text', maxLength: 16, placeholder: 'Ник в Minecraft'});
  F.lic = h('input', {type: 'checkbox', checked: true}); F.eula = h('input', {type: 'checkbox', required: true});
  v.replaceChildren(h('h2', {}, S.servers.length ? 'Новый сервер' : 'Создай первый сервер'),
    dropzone('Есть свой мод? Брось сюда .jar, и Печка сама определит загрузчик и версию', '.jar', true, got), ver,
    h('form', {onsubmit: act(async e => {
      e.preventDefault();
      const r = await api('create', {name: F.name.value, mc: sels.value, loader, admin: F.admin.value, eula: F.eula.checked, license: F.lic.checked});
      creating = false; sel = r.id; tab = 'game';
      if (mod && loader !== 'vanilla') { const files = mod; toast('Моды добавлю, как только сервер подготовится'); const w = setInterval(act(async () => { if (S && !S.task.active && cur()) { clearInterval(w); for (const f of files) await api(`s/${r.id}/mods`, form(f)); toast('Твои моды добавлены'); if (tab === 'mods') render(); } }), 1200); }
      S.servers.push({id: r.id, name: F.name.value, mc: sels.value, loader}); srvKey = tabKey = ''; S.task.active = true; render(); paint();
    })}, lp,
      h('div', {className: 'form'}, h('label', {}, 'Версия Minecraft', sels, h('small', {}, 'У друга должна быть точно такая же')), h('label', {}, 'Название', F.name), h('label', {}, 'Твой ник', F.admin, h('small', {}, 'Необязательно. Нужен, чтобы сделать тебя админом'))),
      h('div', {style: 'margin-top:14px'}, h('label', {className: 'chk'}, F.lic, h('span', {}, 'Проверять лицензию', h('small', {}, 'Выключи, если у тебя или у друга игра без лицензии'))),
        h('label', {className: 'chk'}, F.eula, h('span', {}, 'Я согласен с ', h('a', {href: 'https://aka.ms/MinecraftEULA', target: '_blank', rel: 'noreferrer'}, 'правилами Minecraft (EULA)')))),
      h('button', {className: 'btn main'}, 'Создать сервер')));
  try { versions = versions || await api('versions'); sels.replaceChildren(...versions.map(x => h('option', {value: x}, x))); if (versions.includes('1.21.1')) sels.value = '1.21.1'; }
  catch (e) { sels.replaceChildren(h('option', {value: ''}, 'Нет интернета')); toast(up(e.message), true); }
}

$('go').onclick = act(async () => {
  if (S.state) { if (S.players.length && !confirm('На сервере играют: ' + S.players.join(', ') + '. Остановить?')) return; await api(`s/${S.cur}/stop`, {}); }
  else { tab = 'game'; await api(`s/${sel}/start`, {}); S.state = 1; S.cur = sel; S.task.active = true; tabKey = ''; render(); }
  paint();
});
$('quit').onclick = act(async () => { if (confirm(S.state ? 'Остановить сервер, сохранить мир и закрыть Печку?' : 'Закрыть Печку?')) { await api('quit', {}); $('status').textContent = 'Закрываюсь…'; } });
poll();
