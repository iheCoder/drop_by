'use strict';

// 阅读时仍由原阅读器绘制整篇文章。编辑时只有一个文档和一个选区，
// 语法显隐只是视图装饰，不向原稿插入占位文字或媒体控件。
const manuscript = (() => {
  const {
    EditorState,
    EditorView,
    StateField,
    Decoration,
    WidgetType,
    history,
    historyKeymap,
    standardKeymap,
    keymap,
    parser,
    GFM,
  } = MarkdownRuntime;
  const markdown = parser.configure(GFM);
  class Preview extends WidgetType {
    constructor(source) {
      super();
      this.source = source;
    }
    eq(other) {
      return this.source === other.source;
    }
    toDOM() {
      const template = document.createElement('template');
      template.innerHTML = media.markdown(this.source);
      const root = template.content.firstElementChild;
      media.mount(root);
      return root;
    }
    ignoreEvent(e) {
      return !!e.target.closest('button,a,.media-ui,video,audio,input');
    }
  }
  function decorations(state, tree) {
    const { doc } = state,
      head = state.selection.main.head;
    const line = doc.lineAt(head),
      ranges = [];
    const mark = (name, from, to) => {
      if (from < to) ranges.push(Decoration.mark({ class: 'prose-' + name }).range(from, to));
    };
    const hide = (from, to) => {
      if (from < to) ranges.push(Decoration.replace({}).range(from, to));
    };
    const styleLine = (pos, cls) => ranges.push(Decoration.line({ class: cls }).range(doc.lineAt(pos).from));
    tree.iterate({
      enter(node) {
        const { name, from, to } = node;
        const active = from <= line.to && to >= line.from;
        if (name === 'Document') return;
        // 表格和单独一行的媒体链接在未编辑时沿用作品的渲染与协议检查。
        if (
          !active &&
          (name === 'Table' ||
            name === 'HorizontalRule' ||
            (name === 'Paragraph' &&
              /^(?:!?\[.*?\]\(.+?\)|https?:\/\/\S+|\/api\/\S+)$/.test(doc.sliceString(from, to))))
        ) {
          ranges.push(
            Decoration.replace({ block: true, widget: new Preview(doc.sliceString(from, to)) }).range(from, to)
          );
          return false;
        }
        if (/^ATXHeading/.test(name)) styleLine(from, 'prose-heading level-' + name.at(-1));
        if (name === 'Blockquote') styleLine(from, 'prose-quote');
        if (name === 'FencedCode' || name === 'CodeBlock') mark('code', from, to);
        if (name === 'StrongEmphasis') mark('strong', from, to);
        if (name === 'Emphasis') mark('em', from, to);
        if (name === 'Strikethrough') mark('del', from, to);
        if (name === 'InlineCode') mark('code', from, to);
        if (name === 'Link') mark('link', from, to);
        if (active) return;
        if (name === 'HeaderMark' || name === 'QuoteMark') {
          hide(from, to + (doc.sliceString(to, to + 1) === ' ' ? 1 : 0));
        } else if (['EmphasisMark', 'CodeMark', 'StrikethroughMark', 'CodeInfo'].includes(name)) hide(from, to);
        else if (name === 'Link' || name === 'Image') {
          const marks = node.node.getChildren('LinkMark');
          if (marks.length >= 2) {
            hide(from, marks[0].to);
            hide(marks[1].from, to);
          }
          return false;
        }
      },
    });
    return Decoration.set(ranges, true);
  }
  // 方向键只切换当前行的显示方式。光标在同一行移动时复用解析结果。
  function layout(state, tree = markdown.parse(state.doc.toString())) {
    return { tree, ranges: decorations(state, tree) };
  }
  const formatting = StateField.define({
    create: (state) => layout(state),
    update(value, tr) {
      if (tr.docChanged) return layout(tr.state);
      if (
        !tr.selection ||
        tr.state.doc.lineAt(tr.selection.main.head).from ===
          tr.startState.doc.lineAt(tr.startState.selection.main.head).from
      )
        return value;
      return layout(tr.state, value.tree);
    },
    provide: (field) => EditorView.decorations.from(field, (value) => value.ranges),
  });

  // 链接地址里可能也包含紧随链接的同一句话。对齐时隐藏不可见的地址，
  // 保持每个 UTF-16 位置不变，避免把正文选区误落在 URL 里。
  function alignmentText(raw) {
    if (!raw.includes(']')) return raw;
    let result = '', pos = 0;
    markdown.parse(raw).iterate({
      enter(node) {
        if (node.name !== 'Link' && node.name !== 'Image') return;
        const close = node.node.getChildren('LinkMark')[1];
        const start = node.name === 'Image' ? node.from : close?.to;
        if (start == null || start === node.to) return;
        result += raw.slice(pos, start) + '\0'.repeat(node.to - start);
        pos = node.to;
        return false;
      },
    });
    return result + raw.slice(pos);
  }
  // 预览位置按 DOM 中的可见文字计算，编辑位置按 Markdown 源文件计算。
  // 对齐单个块可避免把井号、链接地址、加粗符号或相同段落算进光标偏移。
  function translate(before, after, offset, end = false, exact = false) {
    if (before === after) return offset;
    const parts = Diff.diffChars(before, after, { timeout: 30 });
    if (!parts) return exact ? null : Math.min(after.length, offset);
    let pos = 0,
      other = 0;
    for (const part of parts) {
      if (part.added) {
        other += part.value.length;
        continue;
      }
      const next = pos + part.value.length;
      if (offset < next || (end && offset === next)) return other + (part.removed ? 0 : offset - pos);
      pos = next;
      if (!part.removed) other += part.value.length;
    }
    return other;
  }
  // 预览中选中整个链接或强调片段时，也带上成对的语法。只选其中几个字时，
  // 则原样保留选区两侧的标记。内层先处理，兼容链接里还有加粗的情况。
  function includeMarkup(raw, from, to) {
    markdown.parse(raw).iterate({
      enter: (node) => node.from <= to && node.to >= from,
      leave(node) {
        if (!['StrongEmphasis', 'Emphasis', 'Strikethrough', 'InlineCode', 'Link'].includes(node.name)) return;
        const open = node.node.firstChild;
        const close = node.name === 'Link' ? node.node.getChildren('LinkMark')[1] : node.node.lastChild;
        if (!open || !close || from > open.to || to < close.from) return;
        if (from === open.to) from = node.from;
        if (to === close.from) to = node.to;
      },
    });
    return { from, to };
  }
  function sourcePosition(s, root, node, offset, end = false) {
    const parent = node.nodeType === 3 ? node.parentElement : node;
    const el = parent.closest('.editable-block') || root;
    const part = el.partRange || { start: 0, end: s.content.length };
    const range = document.createRange();
    range.selectNodeContents(el);
    range.setEnd(node, offset);
    const position = media.rangeText(range).length;
    const raw = s.content.slice(part.start, part.end);
    return part.start + translate(media.sourceText(el), alignmentText(raw), position, end);
  }
  const normalized = (text) => text.replace(/\r\n?/g, '\n');
  function sourceIndex(text, pos) {
    if (!text.includes('\r')) return pos;
    for (let i = 0; i < pos; i++)
      if (text[i] === '\r' && text[i + 1] === '\n') {
        pos++;
        i++;
      }
    return pos;
  }
  // 只把发生变更的范围写回，保留未触碰段落的换行风格和原始 Markdown。
  function applyChanges(s, update) {
    const body = s.content.slice(s.prefix.length);
    let next = s.prefix,
      cursor = 0;
    update.changes.iterChanges((from, to, _a, _b, insert) => {
      next += body.slice(cursor, sourceIndex(body, from)) + insert.toString().replaceAll('\n', s.lineBreak);
      cursor = sourceIndex(body, to);
    });
    if (!body && s.prefix && !s.prefix.endsWith('\n') && next.length > s.prefix.length) {
      next = s.prefix + s.lineBreak + s.lineBreak + next.slice(s.prefix.length);
      s.prefix += s.lineBreak + s.lineBreak;
    }
    s.content = next + body.slice(cursor);
    queueEdit(s, update.view.composing);
  }
  function projection(s) {
    if (s.projection?.source !== s.content) {
      const template = document.createElement('template');
      template.innerHTML = media.markdown(s.content);
      const root = template.content.firstElementChild;
      const aligned = mapMarkdown(s, root, false);
      s.projection = { source: s.content, root, aligned };
    }
    return s.projection;
  }
  // 阅读态（包括历史版本）的选区在渲染文字里。只对齐首尾两块，块间空行、
  // 强调标记和链接地址直接从同一版本原稿切取，不用全文搜索猜测重复句的位置。
  function previewRange(s, passage) {
    const { root, aligned } = projection(s);
    if (!aligned) return;
    const first = passage.start, last = first + passage.text.length;
    if (media.sourceText(root).slice(first, last) !== passage.text) return;
    let offset = 0, from;
    for (const block of root.childNodes) {
      const text = block.nodeType === 3 ? block.data : media.sourceText(block);
      const next = offset + text.length;
      if (block.partRange && first < next && last > offset) {
        const { start, end } = block.partRange;
        if (first >= offset || last <= next) {
          const raw = s.content.slice(start, end);
          const alignedText = alignmentText(raw);
          const left = first < offset ? 0 : translate(text, alignedText, first - offset, false, true);
          const right = last > next ? raw.length : translate(text, alignedText, last - offset, true, true);
          if (left == null || right == null) return;
          const span = includeMarkup(raw, left, right);
          if (first >= offset) from = start + span.from;
          if (last <= next && from != null) return { from, to: start + span.to };
        }
      }
      offset = next;
    }
  }
  // 编辑器直接提供原稿选区。仅在引用时把 UTF-16 换成 recall 所用的字符数，
  // 避免在长稿里拖动鼠标的每一帧都扫描从开头到选区的文字。
  function quoteSource(s, passage) {
    const range = passage.range || previewRange(s, passage);
    if (!range || range.from >= range.to) return;
    const old_text = s.content.slice(range.from, range.to);
    return { offset: Array.from(s.content.slice(0, range.from)).length, old_text };
  }
  function editorSelection(s, fromPreview = false) {
    const view = s.editor;
    if (!view || !view.hasFocus) return;
    const { from, to, empty } = view.state.selection.main;
    if (empty) {
      if (pickedPassage && !pickingPassage) clearPickedPassage();
      return;
    }
    // 与历史引用共用渲染后的 UTF-16 偏移，跨段选择后依然能回到原句。
    const { root } = projection(s);
    const body = s.content.slice(s.prefix.length);
    function visible(at, end) {
      const block = [...root.children].find((el) => el.partRange?.end >= at);
      if (!block) return media.sourceText(root).length;
      const r = document.createRange();
      r.selectNodeContents(root);
      r.setEndBefore(block);
      const { start, end: limit } = block.partRange;
      return (
        media.rangeText(r).length +
        translate(alignmentText(s.content.slice(start, limit)), media.sourceText(block), Math.max(0, at - start), end)
      );
    }
    const range = {
      from: s.prefix.length + sourceIndex(body, from),
      to: s.prefix.length + sourceIndex(body, to),
    };
    const start = visible(range.from, false),
      raw = media.sourceText(root).slice(start, visible(range.to, true));
    if (!raw.trim()) {
      clearPickedPassage();
      return;
    }
    pickedPassage = { text: raw.trim(), start: start + raw.length - raw.trimStart().length };
    // 阅读态拖选会自动进入编辑器。第一次仍按读者看见的格式边界引用，
    // 在编辑器中重新选择时则完全遵循真实的源码选区。
    if (!fromPreview) pickedPassage.range = range;
    updateReadingActions();
    positionEditorTools();
  }
  function positionEditorTools() {
    const selection = getSelection(),
      view = editSession?.editor;
    if (
      !view ||
      !pickedPassage ||
      !selection.rangeCount ||
      selection.isCollapsed ||
      !view.dom.contains(selection.anchorNode)
    )
      return;
    const range = selection.getRangeAt(0),
      rect = range.getBoundingClientRect(),
      port = pane.getBoundingClientRect();
    if (rect.top < port.bottom && rect.bottom > port.top) showSelection(range);
  }
  // 编辑区首次排版、键盘跨屏选中时可能触发外层滚动，等布局完成再定位工具条。
  pane.addEventListener(
    'scroll',
    () => {
      if (editSession?.editor && pickedPassage) requestAnimationFrame(positionEditorTools);
    },
    { passive: true }
  );
  function changes(s, update) {
    if (update.docChanged) applyChanges(s, update);
    if (update.selectionSet || update.docChanged) {
      cancelAnimationFrame(s.selectionFrame);
      s.selectionFrame = requestAnimationFrame(() => editorSelection(s));
    }
  }
  function open(s, root, anchor, head, top) {
    const duplicate = $('story-heading').partRange.heading;
    const cut = duplicate
      ? duplicate.end + (s.content.slice(duplicate.end).match(/^(?:\r\n?|\n){1,2}/)?.[0].length || 0)
      : 0;
    s.prefix = s.content.slice(0, cut);
    s.lineBreak = s.content.match(/\r\n?|\n/)?.[0] || '\n';
    const doc = normalized(s.content.slice(cut));
    const pos = (n) => normalized(s.content.slice(cut, Math.max(cut, n))).length;
    const selection = { anchor: pos(anchor), head: pos(head) };
    // 同一篇在预览和编辑间切换时仍保留撤销栈。切换版本时由新会话建立自己的栈。
    const state =
      s.cmState?.doc.toString() === doc
        ? s.cmState.update({ selection }).state
        : EditorState.create({
            doc,
            selection,
            extensions: [
              EditorView.lineWrapping,
              history(),
              keymap.of([...historyKeymap, ...standardKeymap]),
              formatting,
              EditorView.editorAttributes.of({ class: 'manuscript' }),
              EditorView.contentAttributes.of({ 'aria-label': '编辑 Markdown', spellcheck: 'false' }),
              EditorView.updateListener.of((update) => changes(s, update)),
            ],
          });
    const before = pane.scrollTop;
    const view = (s.editor = new EditorView({ state, parent: root.parentElement }));
    root.hidden = true;
    pane.scrollTop = before;
    s.box = view.contentDOM;
    view.contentDOM.addEventListener('blur', () => closeMarkdown(s));
    view.contentDOM.addEventListener('compositionend', () => {
      if (s.dirty) queueEdit(s, false);
    });
    view.focus();
    // 用点击行相对视口的位置对齐两种排版，长文进入编辑时不会跳到开头。
    if (top != null) {
      const p = selection.head;
      const estimate = view.documentTop + view.lineBlockAt(p).top;
      pane.scrollTop += estimate - top;
      view.requestMeasure({
        read: () => view.coordsAtPos(p)?.top,
        write: (y) => {
          if (y != null && s.editor === view) pane.scrollTop += y - top;
        },
      });
    }
    s.selectionFrame = requestAnimationFrame(() => editorSelection(s, true));
    updateProgress();
  }
  function begin(event) {
    const s = editSession;
    const el = event.target.closest('.editable-block');
    if (
      !el ||
      !s ||
      s.box ||
      s.recover ||
      $('edit-history') ||
      pickingPassage ||
      event.target.closest('a,button,.media-ui,input,video,audio,textarea')
    )
      return;
    const sel = getSelection();
    if (el.id === 'story-heading') {
      if (sel.isCollapsed) editTitle(s);
      return;
    }
    const root = el.closest('.markdown');
    if (!sel.isCollapsed && root.contains(sel.anchorNode) && root.contains(sel.focusNode)) {
      const range = sel.getRangeAt(0);
      const start = sourcePosition(s, root, range.startContainer, range.startOffset);
      const end = sourcePosition(s, root, range.endContainer, range.endOffset, true);
      const backwards = sel.anchorNode === range.endContainer && sel.anchorOffset === range.endOffset;
      const rects = range.getClientRects();
      const rect = backwards ? rects[0] : rects[rects.length - 1];
      open(s, root, backwards ? end : start, backwards ? start : end, rect?.top);
      return;
    }
    let pos = el.partRange.start,
      y = el.getBoundingClientRect().top;
    if (event.type === 'click') {
      const caret = document.caretPositionFromPoint?.(event.clientX, event.clientY);
      const fallback = !caret && document.caretRangeFromPoint?.(event.clientX, event.clientY);
      const node = caret?.offsetNode || fallback?.startContainer;
      if (node && el.contains(node)) {
        const offset = caret?.offset ?? fallback.startOffset;
        pos = sourcePosition(s, root, node, offset);
        const r = document.createRange();
        r.setStart(node, offset);
        r.collapse(true);
        const rect = r.getBoundingClientRect();
        if (rect.height) y = rect.top;
      }
    }
    open(s, root, pos, pos, y);
  }
  return { begin, sourceIndex, quoteSource };
})();

function closeMarkdown(s) {
  const view = s.editor;
  if (!view) return;
  const root = pane.querySelector('#artifact-quote-text > .markdown');
  const pos = view.state.selection.main.head;
  const offset = s.prefix.length + manuscript.sourceIndex(s.content.slice(s.prefix.length), pos);
  const y = view.coordsAtPos(pos)?.top,
    scroll = pane.scrollTop;
  cancelAnimationFrame(s.selectionFrame);
  s.cmState = view.state;
  s.editor = s.box = null;
  view.destroy();
  if (s !== editSession || !root) return;
  root.hidden = false;
  repaintMarkdown(s);
  pane.scrollTop = scroll;
  const anchor = [...root.children].find((el) => !el.hidden && el.partRange?.end >= offset);
  if (anchor && y != null && y >= pane.getBoundingClientRect().top && y <= pane.getBoundingClientRect().bottom) {
    const rect = anchor.getBoundingClientRect();
    if (rect.bottom < y || rect.top > y) pane.scrollTop += rect.top - y;
  }
  if (!s.error) flushEdits(s).then(syncArtifact);
}
pane.addEventListener('click', manuscript.begin);
// 跨段拖选时 click 的目标可能是整篇正文。用松开位置所在段落接管同一选区。
pane.addEventListener('pointerup', (e) => {
  if (e.button !== 0 || getSelection().isCollapsed || e.pointerType === 'touch') return;
  const s = editSession;
  requestAnimationFrame(() => {
    if (editSession === s && !s?.box && !getSelection().isCollapsed) manuscript.begin(e);
  });
});
pane.addEventListener('keydown', (e) => {
  if (e.key === 'Enter' && e.target.matches('.editable-block')) {
    e.preventDefault();
    manuscript.begin(e);
  }
});
