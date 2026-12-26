import { get, readout } from './shell';
import type { motion } from './motion';

/** The account page answers some of its forms with a new version of itself. */
export function showProfile(source: ParentNode) {
  const desk = get('#editor .desk');
  const cells = [...source.querySelectorAll('.profile-cell strong')].map(cell => cell.textContent!.trim());
  readout('参赛账号', cells[1] ?? '', '', cells[0] ?? '', [cells[2], cells[3]].filter(Boolean).join(' · '));
  desk.classList.add('fm-desk', 'profile');
  const section = get('section', source);
  section.querySelector('h1')?.remove();
  desk.replaceChildren(section);
}

// Lists, articles and the profile use the arena with the paper fully open.
export function mountDirectory(page: string, source: HTMLElement, camera: ReturnType<typeof motion>) {
  const main = get('main'), editor = get('#editor'), desk = get('.desk', editor);
  const heading = source.querySelector('h1'), title = heading?.textContent?.trim() || '';
  const text = (selector: string) => source.querySelector(selector)?.textContent?.trim() ?? '';
  const count = (selector: string) => String(source.querySelectorAll(selector).length).padStart(2, '0');
  main.dataset.mode = 'directory';
  get('#instrument').hidden = false;
  editor.inert = false;
  get('#standings').hidden = true;
  let label = title;
  if (page === 'boards') {
    const n = count('.poster-track');
    readout('开放榜单', n, '组', '', n === '00' ? '暂无开放的排行榜' : '选择组别查看排名');
    desk.append(get('.editorial-board', source));
  } else if (page === 'submissions') {
    const n = count('.poster-track');
    readout('我的赛道', n, '组', '', n === '00' ? '还没有可提交的赛道' : '选择组别提交成绩');
    const list = get('.editorial-board', source);
    if (n === '00') {
      const empty = get('.empty', list), link = document.createElement('a');
      empty.textContent = '你还没有报名需要线上提交成绩的组别。';
      link.href = '/races#registration';
      link.className = 'step';
      link.textContent = '去报名';
      list.append(link);
    }
    desk.append(list);
  } else if (page === 'auth_account') {
    showProfile(source);
  } else {
    const post = page === 'forum_post';
    if (post) {
      const topic = get('.forum-topic', source);
      label = topic.dataset.kind || '教程资料';
      readout('发布于', topic.dataset.date ?? '', '', '', '');
    } else {
      readout('本页内容', count('.forum-entry,.forum-pins .item'), '篇', '', '');
      heading?.remove();
    }
    desk.classList.add('docs');
    desk.append(...source.childNodes);
  }
  const titleBar = document.createElement(page === 'forum_post' ? 'div' : 'h2');
  titleBar.className = 'directory-title';
  titleBar.textContent = label;
  desk.before(titleBar);
  camera.open('directory');
}
