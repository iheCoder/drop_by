// 只打包第三方依赖。正式服务直接嵌入产物，启动和运行都不需要 Node 或 CDN。
import { build } from 'esbuild';
import { readFileSync, writeFileSync } from 'node:fs';
const vendor = '../../internal/dropby/web/vendor/';
const { metafile } = await build({
  stdin: {
    contents: `
    export {EditorState, StateField} from '@codemirror/state';
    export {EditorView, Decoration, WidgetType, keymap} from '@codemirror/view';
    export {history, historyKeymap, standardKeymap} from '@codemirror/commands';
    export {parser, GFM} from '@lezer/markdown';
  `,
    resolveDir: process.cwd(),
  },
  bundle: true,
  minify: true,
  format: 'iife',
  globalName: 'MarkdownRuntime',
  outfile: vendor + 'markdown-runtime.min.js',
  metafile: true,
});
const modules = new Set(
  Object.keys(metafile.inputs)
    .map((file) => file.match(/^node_modules\/(?:@[^/]+\/)?[^/]+/)?.[0])
    .filter(Boolean)
);
const notices = [...modules].sort().map((dir) => {
  const { name, version } = JSON.parse(readFileSync(dir + '/package.json', 'utf8'));
  return name + ' ' + version + '\n' + readFileSync(dir + '/LICENSE', 'utf8').trim();
});
writeFileSync(vendor + 'markdown-runtime-LICENSE.txt', notices.join('\n\n') + '\n');
