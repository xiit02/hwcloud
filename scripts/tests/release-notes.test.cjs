'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { spawnSync } = require('node:child_process');
const root = path.resolve(__dirname, '../..');
const python = process.env.PYTHON || (process.platform === 'win32' ? 'python' : 'python3');
const temp = fs.mkdtempSync(path.join(os.tmpdir(), 'cloudgrow-notes-'));
const script = path.join(root, 'scripts/release_notes.py');
const out = path.join(temp, 'notes.md');
function run(tag, custom='') {
  const result = spawnSync(python, [script, '--tag', tag, '--repo', 'example/project', '--changelog', path.join(root, 'CHANGELOG.md'), '--output', out], {env:{...process.env, PYTHONDONTWRITEBYTECODE:'1', CUSTOM_NOTES:custom}, encoding:'utf8'});
  if (result.error) throw result.error;
  return result;
}
try {
  assert(fs.readFileSync(path.join(root,'internal/web/overview.go'),'utf8').includes('"3.2.6"'));
  assert(fs.readFileSync(path.join(root,'internal/web/static/index.html'),'utf8').includes('>v3.2.6<'));
  assert.equal(run('v3.2.6').status,0);
  const latest = fs.readFileSync(out,'utf8');
  assert(latest.includes('v3.2.6/cloudgrow-win-amd64.zip'));
  assert(latest.includes('ghcr.io/example/project:3.2.6'));
  assert(latest.includes('/compare/v3.2.5...v3.2.6'));
  assert(latest.includes('通用 Webhook'));
  assert(latest.includes('应用到全部账号'));
  assert(latest.includes('### Windows 桌面 / 云电脑'));
  assert(!/<\/?(?:details|summary)\b/i.test(latest));
  assert.equal(run('v3.2.2').status,0);
  const text = fs.readFileSync(out,'utf8');
  assert(text.includes('v3.2.2/cloudgrow-win-amd64.zip'));
  assert(text.includes('ghcr.io/example/project:3.2.2'));
  assert(text.includes('/compare/v3.2.0...v3.2.2'));
  assert(text.includes('### Windows 桌面 / 云电脑'));
  assert(!/<\/?(?:details|summary)\b/i.test(text));
  assert(!text.includes('Server酱'));
  assert(!text.includes('先验证后保存'));
  assert.notEqual(run('v9.9.9').status,0,'must not fall back to unreleased notes');
  assert.equal(run('v9.9.9','Custom release summary').status,0);
  assert(fs.readFileSync(out,'utf8').includes('Custom release summary'));
  assert.equal(run('v3.2.0').status,0);
  assert(!fs.readFileSync(out,'utf8').includes('/compare/'));
  console.log('PASS: release notes use exact versions, stable downloads, custom overrides and portable Markdown headings');
} finally {
  fs.rmSync(temp,{recursive:true,force:true});
}
