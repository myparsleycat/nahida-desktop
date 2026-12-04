import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { copyFile, mkdir, mkdtemp, readFile, readdir, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { gunzipSync, gzipSync } from 'node:zlib';

function capture(records) {
  return Buffer.concat(records.flatMap(([name, data]) => {
    const filename = Buffer.from(name);
    const header = Buffer.alloc(8);
    header.writeUInt32LE(filename.length, 0);
    header.writeUInt32LE(data.length, 4);
    return [header, filename, data];
  }));
}

for (const script of ['skowt', 'warfarin']) {
  test(`${script} splits a capture into ordered batches and raw originals`, async (t) => {
    const dir = await mkdtemp(path.join(tmpdir(), 'nahida-capture-'));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const entry = path.join(dir, script, 'split.mjs');
    const work = path.join(dir, script, 'work');
    await mkdir(path.join(work, 'incoming'), { recursive: true });
    await copyFile(new URL(`./${script}/split.mjs`, import.meta.url), entry);
    await copyFile(new URL('./split-capture.mjs', import.meta.url), path.join(dir, 'split-capture.mjs'));

    const file = 'efmi-sample.bin.gz';
    const model = Buffer.alloc(20 * 1024, 0xac);
    const texture = Buffer.from([0, 1, 255]);
    const meta = Buffer.from('{}');
    const input = capture([
      ['motion/efmi/sample/model.glb', model],
      ['original/efmi/sample/textures/텍스처.bin', texture],
      ['motion/efmi/sample/meta.json', meta],
    ]);
    await writeFile(path.join(work, 'incoming', file), gzipSync(input));
    assert.equal(execFileSync(process.execPath, [entry], { cwd: dir, encoding: 'utf8' }).trim(), `${file} motion,original`);

    const batches = path.join(work, 'batches');
    assert.deepEqual((await readdir(batches)).sort(), ['motion', 'original']);
    assert.deepEqual(await readdir(path.join(batches, 'motion')), [file]);
    assert.deepEqual(await readdir(path.join(batches, 'original')), [file]);
    assert.deepEqual(
      gunzipSync(await readFile(path.join(batches, 'motion', file))),
      capture([['efmi/sample/model.glb', model], ['efmi/sample/meta.json', meta]]),
    );
    assert.deepEqual(
      gunzipSync(await readFile(path.join(batches, 'original', file))),
      capture([['efmi/sample/textures/텍스처.bin', texture]]),
    );
    const raw = path.join(work, 'raw-original', 'efmi', 'sample');
    assert.deepEqual(await readdir(raw), ['textures']);
    assert.deepEqual(await readFile(path.join(raw, 'textures', '텍스처.bin')), texture);
  });
}
