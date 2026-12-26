const $ = selector => document.querySelector(selector);
const all = selector => [...document.querySelectorAll(selector)];
const groups = all('.lab-content section');
for (const group of groups) {
  const link = document.createElement('a');
  link.href = '#' + group.id;
  link.textContent = group.querySelector('h2').textContent;
  $('#index').append(link);
}
function highlight() {
  const current = groups.filter(group => group.getBoundingClientRect().top < 125).pop() || groups[0];
  for (const link of $('#index').children) {
    if (link.hash === '#' + current.id) {
      if (!link.hasAttribute('aria-current')) {
        link.setAttribute('aria-current','location');
        $('#index').scrollLeft = link.offsetLeft - innerWidth * .15;
      }
    } else link.removeAttribute('aria-current');
  }
}
addEventListener('scroll', highlight, {passive:true});
highlight();

function inspect(doc, source) {
  function measure(event) {
    const el = event.target.closest('button,a,input,select,textarea,summary,progress,.badge,.tag,.notice,.error');
    if (!el) return;
    const css = doc.defaultView.getComputedStyle(el);
    const box = el.getBoundingClientRect();
    const name = el.localName + (el.id ? '#' + el.id : el.className ? '.' + el.classList[0] : el.type ? '[' + el.type + ']' : '');
    $('#inspect').textContent = [source, name, Math.round(box.width)+' × '+Math.round(box.height)+' px',
      '字号 '+css.fontSize, '字重 '+css.fontWeight, '边框 '+css.borderWidth, '圆角 '+css.borderRadius, '内边距 '+css.padding].join('　');
  }
  doc.addEventListener('pointerdown', measure);
  doc.addEventListener('focusin', measure);
  doc.addEventListener('click', e => {
    const a = e.target.closest('a[href="#"]');
    if (!a) return;
    e.preventDefault();
    if (a.closest('.tabs')) {
      a.parentElement.querySelector('.active')?.classList.remove('active');
      a.classList.add('active');
    }
  });
}
inspect(document,'参赛端');
const system = matchMedia('(prefers-color-scheme: dark)');
const darkRules = [...$('#scene').sheet.cssRules].filter(rule =>
  rule.media && /prefers-color-scheme:\s*dark/.test(rule.conditionText));
function appearance() {
  const value = $('#theme').value;
  const dark = value === 'auto' ? system.matches : value === 'dark';
  for (const rule of darkRules) rule.media.mediaText = dark ? 'all' : 'not all';
  document.documentElement.style.colorScheme = dark ? 'dark' : 'light';
  for (const frame of all('iframe')) {
    frame.contentDocument.documentElement.dataset.theme = dark ? 'dark' : 'light';
  }
}
$('#theme').onchange = appearance;
system.onchange = appearance;
appearance();

for (const template of all('template')) {
  const frame = document.createElement('iframe');
  frame.title = template.previousElementSibling.textContent;
  frame.onload = () => {
    const doc = frame.contentDocument;
    appearance();
    inspect(doc,'经典后台');
    new ResizeObserver(() => {
      frame.style.height = Math.ceil(doc.querySelector('#example').getBoundingClientRect().height) + 'px';
    }).observe(doc.querySelector('#example'));
  };
  frame.srcdoc = '<!doctype html><html lang="zh-CN"><link rel="stylesheet" href="/site.css"><link rel="stylesheet" href="/controls.css">' +
    '<style>body{display:block;margin:0;padding:0;min-height:0}#example{display:flow-root;padding:6px}' +
    '.notice-demo{padding:14px;gap:16px}.notice-demo .row{gap:12px}' +
    '@media(max-width:420px){.notice-demo{padding:10px;gap:12px}}</style>' +
    '<body><div id="example">'+template.innerHTML+'</div></body></html>';
  template.replaceWith(frame);
}
$('#reset').onclick = () => location.reload();
document.addEventListener('submit', e => {
  if (e.target.method === 'dialog') return;
  e.preventDefault();
  if (e.target === $('#validate')) {
    const valid = e.target.checkValidity();
    $('#hint').textContent = valid ? '格式正确' : '学号应为 8 位数字';
    $('#hint').className = valid ? 'notice' : 'error';
    e.target.querySelector('input').setAttribute('aria-invalid', String(!valid));
  } else toast('操作已模拟，未提交数据');
});
$('#toBoard').onclick = e => {
  const open = $('#expanded').hidden;
  $('#expanded').hidden = !open;
  e.currentTarget.setAttribute('aria-expanded',String(open));
  e.currentTarget.textContent = open ? '收起' : '展开';
};
$('.compare').onclick = e => {
  const button = e.currentTarget;
  button.setAttribute('aria-pressed',String(button.getAttribute('aria-pressed') !== 'true'));
};
for (const button of all('.neighbors button')) button.onclick = () => {
  for (const other of all('.neighbors button')) other.setAttribute('aria-pressed',String(button === other));
};
$('#timing').oninput = () => {
  const raw = $('input[name=raw_seconds]').valueAsNumber;
  $('#seconds').value = Number.isFinite(raw) && raw >= 0 ? (raw + ($('#penalty').checked ? 2 : 0)).toFixed(3) : '—';
};
let timeout;
function toast(message) {
  clearTimeout(timeout);
  $('#result').textContent = message;
  $('#result').hidden = false;
  timeout = setTimeout(() => $('#result').hidden = true, 2000);
}
$('#simulate').onclick = () => {
  const btn = $('#simulate');
  btn.disabled = true;
  let value = 0;
  const tick = setInterval(() => {
    value += 5;
    $('progress').value = value;
    $('#percent').textContent = value + '%';
    if (value >= 100) {
      clearInterval(tick);
      btn.disabled = false;
      toast('模拟完成，未上传文件');
    }
  }, 80);
};
$('#alertBtn').onclick = () => $('#feedback').showModal();
$('#toastBtn').onclick = () => toast('已保存示例');
$('#panelBtn').onclick = () => $('#panel').showModal();
$('#panel').onclick = e => { if (e.target.closest('button')) $('#panel').close(); };

function ranks(page) {
  const teams = page === 1 ? ['逐光队','弯道超车队','追风队'] : ['飞驰队','远航队','破晓队'];
  $('.race-board tbody').innerHTML = teams.map((name,i) => {
    const rank = (page-1)*3 + i+1;
    return '<tr class="'+(rank===2?'mine':'')+'"><td class="position">'+rank+'</td><td class="name">'+name+
      '</td><td class="members">示例队员</td><td class="finish"><i></i></td><td class="delta">'+
      (rank===1?'—':'+'+(rank-1).toFixed(3))+'</td><td class="score">'+(11.426+rank).toFixed(3)+'</td></tr>';
  }).join('');
  $('.pagination span').textContent = page + ' / 2';
  $('.pagination button:first-child').disabled = page === 1;
  $('.pagination button:last-child').disabled = page === 2;
}
$('.pagination button:first-child').onclick = () => ranks(1);
$('.pagination button:last-child').onclick = () => ranks(2);
ranks(1);
