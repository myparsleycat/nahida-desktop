import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { copyFile, mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { gunzipSync, gzipSync } from 'node:zlib';
import { bakeEmitter, emitterSettings } from './skowt/effects.mjs';

const IMPORTER = fileURLToPath(new URL('./import-character-original.mjs', import.meta.url));
const MOTION_IMPORTER = fileURLToPath(new URL('./import-character-motion.mjs', import.meta.url));

function glb(json, bin) {
  const text = Buffer.from(JSON.stringify(json), 'utf8');
  const jsonPad = (4 - (text.length % 4)) % 4;
  const binPad = (4 - (bin.length % 4)) % 4;
  const jsonLength = text.length + jsonPad;
  const binLength = bin.length + binPad;
  const out = Buffer.alloc(12 + 8 + jsonLength + 8 + binLength);
  out.writeUInt32LE(0x46546c67, 0);
  out.writeUInt32LE(2, 4);
  out.writeUInt32LE(out.length, 8);
  out.writeUInt32LE(jsonLength, 12);
  out.writeUInt32LE(0x4e4f534a, 16);
  text.copy(out, 20);
  out.fill(0x20, 20 + text.length, 20 + jsonLength);
  out.writeUInt32LE(binLength, 20 + jsonLength);
  out.writeUInt32LE(0x004e4942, 24 + jsonLength);
  bin.copy(out, 28 + jsonLength);
  return out;
}

// A skinned triangle is the least the importer needs to keep a character: one skinned primitive whose vertices
// carry POSITION, JOINTS_0 and WEIGHTS_0, with indices.
function modelGLB() {
  const positions = Buffer.alloc(36);
  Float32Array.from([0, 0, 0, 1, 0, 0, 0, 1, 0]).forEach((value, index) => positions.writeFloatLE(value, index * 4));
  const joints = Buffer.alloc(12);
  const weights = Buffer.alloc(12);
  for (let vertex = 0; vertex < 3; vertex++) {
    weights.writeUInt8(255, vertex * 4);
  }
  const indices = Buffer.alloc(8);
  [0, 1, 2].forEach((index, position) => indices.writeUInt16LE(index, position * 2));
  const bin = Buffer.concat([positions, joints, weights, indices]);
  return glb(
    {
      asset: { version: '2.0' },
      scene: 0,
      scenes: [{ nodes: [0] }],
      nodes: [{ name: 'Armature', children: [1, 2] }, { name: 'Bone' }, { name: 'Body', mesh: 0, skin: 0 }],
      meshes: [
        {
          name: 'Body',
          primitives: [{ attributes: { POSITION: 0, JOINTS_0: 1, WEIGHTS_0: 2 }, indices: 3 }],
        },
      ],
      skins: [{ joints: [1] }],
      accessors: [
        { bufferView: 0, componentType: 5126, count: 3, type: 'VEC3', min: [0, 0, 0], max: [1, 1, 0] },
        { bufferView: 1, componentType: 5121, count: 3, type: 'VEC4' },
        { bufferView: 2, componentType: 5121, count: 3, type: 'VEC4', normalized: true },
        { bufferView: 3, componentType: 5123, count: 3, type: 'SCALAR' },
      ],
      bufferViews: [
        { buffer: 0, byteOffset: 0, byteLength: 36 },
        { buffer: 0, byteOffset: 36, byteLength: 12 },
        { buffer: 0, byteOffset: 48, byteLength: 12 },
        { buffer: 0, byteOffset: 60, byteLength: 8 },
      ],
      buffers: [{ byteLength: bin.length }],
    },
    bin,
  );
}

test('motion skin imports preserve verified draws and remap reordered groups by position', async (t) => {
  const dir = await mkdtemp(path.join(tmpdir(), 'nahida-motion-skins-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const scripts = path.join(dir, 'scripts');
  const viewer = path.join(dir, 'internal', 'tools', 'model_viewer');
  const dumps = path.join(dir, 'dumps');
  const sample = path.join(dumps, 'sample');
  await mkdir(scripts);
  await mkdir(viewer, { recursive: true });
  await mkdir(sample, { recursive: true });
  for (const file of ['import-motion-skins.mjs', 'character-gltf.mjs']) {
    await copyFile(new URL(file, import.meta.url), path.join(scripts, file));
  }

  const packed = gzipSync(modelGLB());
  const row = { file: 'sample.glb.gz', sha256: createHash('sha256').update(packed).digest('hex') };
  await writeFile(path.join(dir, row.file), packed);
  const index = { characters: { zzmi: { sample: row }, srmi: { sample: row }, gimi: { sample: row } } };
  await writeFile(path.join(viewer, 'character_motion_index.json'), JSON.stringify(index));
  const positions = ['0, 0, 0', '-1, 0, 0', '0, 1, 0'];
  const vertices = positions.map(
    (p, i) => `vb0[${i}]+000 POSITION: ${p}\nvb0[${i}]+012 BLENDINDICES: 0`,
  );
  await writeFile(path.join(sample, 'body-vb0=12345678.txt'), ['vertex count: 3', ...vertices].join('\n'));
  const hash = path.join(sample, 'hash.json');
  const entry = { position_vb: '12345678', ib: 'abcdef12', object_indexes: [0, 3] };
  await writeFile(hash, JSON.stringify([entry]));
  const importer = path.join(scripts, 'import-motion-skins.mjs');
  const args = [importer, 'zzmi', dumps, dir];
  execFileSync(process.execPath, args);
  const output = path.join(viewer, 'zzmi_motion_skins.json');
  const original = await readFile(output, 'utf8');
  const palette = JSON.parse(original).sample.palettes[0];
  assert.deepEqual(palette.first, [0, 3]);
  assert.equal(palette.rigid, true);

  await writeFile(hash, JSON.stringify([{ ...entry, object_indexes: [0] }]));
  const legacyIndex = JSON.parse(original);
  delete legacyIndex.sample.palettes[0].rigid;
  await writeFile(output, JSON.stringify(legacyIndex));
  execFileSync(process.execPath, [...args, '--character', 'sample']);
  assert.equal(await readFile(output, 'utf8'), original);

  assert.equal(spawnSync(process.execPath, args).status, 1);
  assert.equal(await readFile(output, 'utf8'), original);
  execFileSync(process.execPath, [...args, '--allow-removals']);
  const reduced = await readFile(output, 'utf8');
  assert.deepEqual(JSON.parse(reduced).sample.palettes[0].first, [0]);
  await writeFile(hash, '[]');
  assert.equal(spawnSync(process.execPath, [...args, '--allow-removals']).status, 1);
  assert.equal(await readFile(output, 'utf8'), reduced);

  const srmi = [importer, 'srmi', dumps, dir];
  const srmiOutput = path.join(viewer, 'srmi_motion_skins.json');
  await writeFile(hash, JSON.stringify([entry]));
  const reordered = ['0, 1, 0', '-1, 0, 0', '0, 0, 0', '0, 1, 0'].map(
    (p, i) => `vb0[${i}]+000 POSITION: ${p}\nvb0[${i}]+012 BLENDINDICES: ${i === 0 || i === 3 ? 0 : 2}`,
  );
  const dump = path.join(sample, 'body-vb0=12345678.txt');
  await writeFile(dump, ['vertex count: 4', ...reordered].join('\n'));
  execFileSync(process.execPath, srmi);
  const mapped = await readFile(srmiOutput, 'utf8');
  assert.deepEqual(JSON.parse(mapped).sample.palettes[0].joints, [-1, -1, 0]);
  await writeFile(dump, ['vertex count: 3', ...vertices].join('\n'));
  assert.equal(spawnSync(process.execPath, srmi).status, 1);
  assert.equal(await readFile(srmiOutput, 'utf8'), mapped);

  const legacy = positions.map(
    (p, i) => `vb0[${i}]+000 POSITION: ${p}\nvb0[${i}]+012 BLENDWEIGHT: 1, 0, 0, 0\nvb0[${i}]+028 BLENDINDICES: 0, 0, 0, 0`,
  );
  await writeFile(dump, ['vertex count: 3', ...legacy].join('\n'));
  const hair = { position_vb: '11223344', ib: '33445566', object_indexes: [0] };
  await writeFile(hash, JSON.stringify([entry, hair]));
  await writeFile(path.join(sample, 'hair-vb0=11223344.txt'), ['vertex count: 4', ...reordered].join('\n'));
  execFileSync(process.execPath, [importer, 'gimi', dumps, dir]);
  const gimiFile = path.join(viewer, 'gimi_motion_skins.json');
  const gimi = JSON.parse(await readFile(gimiFile, 'utf8'));
  assert.deepEqual(gimi.sample.palettes, [
    { hash: entry.ib, first: entry.object_indexes, skin: 0 },
    { hash: hair.ib, first: hair.object_indexes, skin: 0, joints: [-1, -1, 0] },
  ]);

  const incremental = [importer, 'gimi', dumps, dir, '--character', 'sample'];
  index.characters.gimi.other = { ...row, file: 'unavailable.glb.gz' };
  await writeFile(path.join(viewer, 'character_motion_index.json'), JSON.stringify(index));
  await writeFile(gimiFile, JSON.stringify({ ...gimi, other: gimi.sample }));
  await writeFile(hash, JSON.stringify([{ ...entry, object_indexes: [6] }]));
  execFileSync(process.execPath, incremental);
  const merged = JSON.parse(await readFile(gimiFile, 'utf8'));
  assert.deepEqual(merged.sample.palettes, [
    { hash: entry.ib, first: [0, 3, 6], skin: 0 },
    gimi.sample.palettes[1],
  ]);
  assert.deepEqual(merged.other, gimi.sample);

  merged.sample.sha256 = '0'.repeat(64);
  const stale = JSON.stringify(merged);
  await writeFile(gimiFile, stale);
  const status = execFileSync(process.execPath, [importer, '--status', 'gimi'], { encoding: 'utf8' });
  assert.match(status, /1\/2 mapped/);
  assert.match(status, /stale \(1\)  sample/);
  assert.equal(spawnSync(process.execPath, incremental).status, 1);
  assert.equal(await readFile(gimiFile, 'utf8'), stale);
  execFileSync(process.execPath, [...incremental, '--allow-removals']);
  assert.deepEqual(JSON.parse(await readFile(gimiFile, 'utf8')), {
    sample: { sha256: row.sha256, palettes: [{ hash: entry.ib, first: [6], skin: 0 }] },
    other: gimi.sample,
  });
});

// skowt's anim.glb repeats the model's nodes; the importer maps channels by node name.
function animGLB(name = 'Idle') {
  const times = Buffer.alloc(8);
  times.writeFloatLE(0, 0);
  times.writeFloatLE(1, 4);
  const values = Buffer.alloc(24);
  [0, 0, 0, 0, 1, 0].forEach((value, index) => values.writeFloatLE(value, index * 4));
  const bin = Buffer.concat([times, values]);
  return glb(
    {
      asset: { version: '2.0' },
      nodes: [{ name: 'Armature', children: [1, 2] }, { name: 'Bone' }, { name: 'Body' }],
      animations: [
        {
          name,
          channels: [{ sampler: 0, target: { node: 1, path: 'translation' } }],
          samplers: [{ input: 0, output: 1, interpolation: 'LINEAR' }],
        },
      ],
      accessors: [
        { bufferView: 0, componentType: 5126, count: 2, type: 'SCALAR', min: [0], max: [1] },
        { bufferView: 1, componentType: 5126, count: 2, type: 'VEC3' },
      ],
      bufferViews: [
        { buffer: 0, byteOffset: 0, byteLength: 8 },
        { buffer: 0, byteOffset: 8, byteLength: 24 },
      ],
      buffers: [{ byteLength: bin.length }],
    },
    bin,
  );
}

function capture(records) {
  return Buffer.concat(
    records.flatMap(([name, data]) => {
      const filename = Buffer.from(name);
      const header = Buffer.alloc(8);
      header.writeUInt32LE(filename.length, 0);
      header.writeUInt32LE(data.length, 4);
      return [header, filename, data];
    }),
  );
}

test('continuous emission carries fractional particles across loops within each play', () => {
  for (const [duration, rate] of [[0.5, 1], [1, 2]]) {
    const emitter = {
      loop: true, duration, renderer: { mode: 0 }, plays: { Idle: [[0, 4]] },
      emission: { rate: { m: 0, s: rate } },
      start: { startLifetime: { m: 0, s: 0.25 } },
    };
    let count = 0;
    bakeEmitter(emitter, { Idle: { to: 4 } }, {
      floats(samples) {
        for (let i = 0; i < samples.length; i += 4 + 16 * samples[i + 2]) count++;
        return 0;
      },
    });
    assert.equal(count, 4 * rate, `rate ${rate} with loop duration ${duration}`);
  }
});

test('continuous emission replaces a particle at its expiry without skipping a tick', () => {
  const emitter = {
    duration: 1, renderer: { mode: 0 }, plays: { Idle: [[0, 1]] },
    emission: { rate: { m: 0, s: 120 } },
    start: { maxNumParticles: 1, startLifetime: { m: 0, s: 0.05 } },
  };
  const births = [];
  bakeEmitter(emitter, { Idle: { to: 1 } }, {
    floats(samples) {
      for (let i = 0; i < samples.length; i += 4 + 16 * samples[i + 2]) births.push(Math.round(samples[i] * 60));
      return 0;
    },
  });
  assert.deepEqual(births, Array.from({ length: 20 }, (_, i) => i * 3));
});

test('only sustained emission can bridge a single occupied particle slot', () => {
  const emitter = {
    loop: true, renderer: { mode: 0, align: 2 }, plays: { Idle: [[0, null]], Intro: [[0, 0.5]] },
    emission: { rate: { m: 0, s: 100 }, bursts: [[0, { m: 0, s: 1 }, 1, 0]] },
    start: { maxNumParticles: 1, startLifetime: { m: 0, s: 1 } },
  };
  assert.deepEqual(emitterSettings(emitter, 'Intro', 1), { local: true });
  assert.deepEqual(emitterSettings(emitter, 'Idle', 1), { local: true, continuous: true, replacement: 1 / 60 });
  emitter.start.startLifetime.s = 0.005;
  assert.deepEqual(emitterSettings(emitter, 'Idle', 1), { local: true });

  emitter.start.maxNumParticles = 4;
  emitter.plays.Idle = [[0.45, null]];
  for (const rate of [{ m: 0, s: 4 }, { m: 1, s: 4, c: [[0, 1, 0, 0], [1, 0, 0, 0]] }]) {
    emitter.emission.rate = rate;
    assert.deepEqual(emitterSettings(emitter, 'Idle', 1), { local: true, continuous: true, maxParticles: 4, start: 0.45 });
  }
  emitter.emission.rate = { m: 0, s: 0 };
  assert.deepEqual(emitterSettings(emitter, 'Idle', 1), { local: true });
});

test('stores captured props next to the original model and names them in the index', async (t) => {
  const dir = await mkdtemp(path.join(tmpdir(), 'nahida-character-props-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const raw = path.join(dir, 'raw');
  const out = path.join(dir, 'out');
  await mkdir(raw, { recursive: true });

  const model = modelGLB();
  const meta = Buffer.from(JSON.stringify({ source: 'skowt.cc', name: 'Sample', hidden: [] }));
  const source = JSON.parse(model.subarray(20, 20 + model.readUInt32LE(12)));
  source.nodes[0] = { name: 'prop_cup', extras: { attach: 'Hand' }, children: [2], scale: [0, 0, 0] };
  source.scenes[0].nodes.push(3);
  source.nodes.push(
    { name: 'fx_spark', extras: { skowt: { fx: { moves: { Photo: [0.2, 1] } } } }, children: [4] },
    { children: [5, 6, 8], extras: { skowt: { particles: {
      renderer: { enabled: true, mode: 4, meshes: ['a', 'b'] }, duration: 1, plays: { Photo: [[0.2, null]] },
      delay: { m: 0, s: 0.1 }, emission: { bursts: [[0, { m: 0, s: 1 }, 1, 0]] },
      start: { startLifetime: { m: 0, s: 0.5 }, startSize: { m: 0, s: 1 },
        rotation3D: true, startRotationX: { m: 0, s: -3.14159 }, startRotationY: { m: 0, s: 3.14159 } },
    } } } },
    { mesh: 1 },
    { children: [7] },
    { mesh: 1 },
    { children: [9], extras: { skowt: { particles: { plays: { Photo: [] } } } } },
    { children: [10] },
    { mesh: 1 },
  );
  source.meshes.push({ primitives: [{ attributes: { POSITION: 0 }, indices: 3, material: 0 }] });
  source.meshes[0].primitives.push(source.meshes[1].primitives[0]);
  source.materials = [{ name: 'Spark', extras: { game: {
    shaderName: 'miHoYo/Effects/SpiritWolf', blend: { dst: 1, zwrite: 0 }, textures: { _BaseTex: 'spark' },
    colors: { _MainColor: [1, 1, 1, 0] }, floats: { _Opacity: 0.75, _Alpha: 0.5 },
  } } }];
  source.images = [{ name: 'spark', bufferView: 0 }];
  delete source.nodes[2].skin;
  source.meshes[0].primitives[0].attributes = { POSITION: 0 };
  const geometry = model.subarray(28 + model.readUInt32LE(12));
  const keys = new Float32Array([0, 0.416667, 0, 0, 0, 1, 1, 1]);
  source.bufferViews.push({ buffer: 0, byteOffset: geometry.length, byteLength: keys.byteLength });
  source.accessors.push(
    { bufferView: 4, componentType: 5126, count: 2, type: 'SCALAR' },
    { bufferView: 4, byteOffset: 8, componentType: 5126, count: 2, type: 'VEC3' },
  );
  source.animations = [{
    name: 'Photo',
    channels: [{ sampler: 0, target: { node: 0, path: 'scale' } }],
    samplers: [{ input: 4, output: 5, interpolation: 'STEP' }],
  }];
  source.buffers[0].byteLength += keys.byteLength;
  const props = glb(source, Buffer.concat([geometry, Buffer.from(keys.buffer)]));
  await writeFile(
    path.join(raw, 'gimi-sample.bin.gz'),
    gzipSync(
      capture([
        ['gimi/sample/model.glb', model],
        ['gimi/sample/props.glb', props],
        ['gimi/sample/meta.json', meta],
        ['gimi/plain/model.glb', model],
        ['gimi/plain/meta.json', meta],
      ]),
    ),
  );
  execFileSync(process.execPath, [IMPORTER, raw, out], { encoding: 'utf8' });

  const index = JSON.parse(await readFile(path.join(out, 'index.json'), 'utf8'));
  const row = index.characters.gimi.sample;
  const packed = await readFile(path.join(out, row.props.file));
  const bytes = gunzipSync(packed);
  const converted = JSON.parse(bytes.subarray(20, 20 + bytes.readUInt32LE(12)));
  assert.equal(converted.extras.format, 3);
  assert.equal(converted.nodes[0].extras.attach, 'Hand');
  const effect = converted.nodes.find((node) => node.name === 'fx_spark');
  assert.equal(effect?.extras.moves.Photo.from, 0.2);
  const emitted = converted.nodes.filter((node) => node.mesh != null && node.extras?.effect);
  assert.equal(emitted.length, 1);
  const emitter = emitted[0].extras.effect;
  assert.deepEqual(converted.extras.emitters?.[emitter.clips.Photo], { halfTurnX: true, halfTurnY: true });
  const samples = converted.accessors[emitter.clips.Photo];
  const offset = 28 + bytes.readUInt32LE(12) + converted.bufferViews[samples.bufferView].byteOffset;
  assert.equal(Math.round(bytes.readFloatLE(offset) * 100), 30);
  assert.equal(Math.round(bytes.readFloatLE(offset + 4) * 100), 80);
  assert.equal(bytes.readFloatLE(offset + 12), 1, 'particle intervals use the exact timing format');
  const [solid, glow] = converted.meshes[converted.nodes[1].mesh].primitives;
  assert.equal(solid.material, undefined);
  const material = converted.materials[glow.material].extras;
  assert.equal(material.effect.additive, true);
  assert.equal(material.effect.tint[3], 0.375);
  assert.equal(material.textures._MainTex.name, 'spark');
  const scale = converted.animations[0]?.samplers[0]?.output;
  assert.equal(converted.accessors[scale]?.count, 26);
  const mesh = converted.nodes.findIndex((node) => node.mesh != null);
  assert.deepEqual(converted.skins[converted.nodes[mesh].skin].joints, [mesh]);
  assert.equal(row.props.size, packed.length);
  assert.equal(row.props.sha256, createHash('sha256').update(packed).digest('hex'));
  assert.equal(row.props.file, `gimi/sample.props.${row.props.sha256.slice(0, 12)}.glb.gz`);
  assert.equal(index.characters.gimi.plain.props, undefined);
});

// Shapes as skowt serves them: props list each prop's clip windows, and GIMI adds the weapon-bone transform.
const PROPS = [{ slug: 'weapon', label: 'Weapon', moves: { Idle: [0, 4] } }];
const HOLD = {
  r: [0, 0, 0, 1],
  s: [1, 1, 1],
  t: [0, 0, 0],
  bone: 'WeaponHold',
  sheath: { r: [0.13051, -0.694958, 0.016832, 0.706906], t: [0.4, -0.334, -0.194], bone: 'Bip001 Spine2' },
};

test('carries captured props and both levels of hold into the motion extras', async (t) => {
  const dir = await mkdtemp(path.join(tmpdir(), 'nahida-character-props-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const raw = path.join(dir, 'raw');
  const out = path.join(dir, 'out');
  await mkdir(raw, { recursive: true });

  const model = modelGLB();
  const anim = animGLB();
  const clipHold = {
    bone: 'Bip001 L Hand',
    keys: [
      [0, [0, 0, 0], [0, 0, 0, 1]],
      [1, [0.1, 0, 0], [0.5, 0.5, 0.5, 0.5]],
    ],
  };
  const meta = (extra) =>
    Buffer.from(
      JSON.stringify({ source: 'skowt.cc', name: 'Sample', animations: [{ name: 'Idle' }], hidden: [], ...extra }),
    );
  await writeFile(
    path.join(raw, 'gimi-sample.bin.gz'),
    gzipSync(
      capture([
        ['gimi/sample/model.glb', model],
        ['gimi/sample/anim.glb', anim],
        ['gimi/sample/animMore.glb', animGLB('Attack')],
        [
          'gimi/sample/meta.json',
          meta({ props: PROPS, hold: HOLD, animations: [{ name: 'Idle' }, { name: 'Attack', file: 2, hold: clipHold }] }),
        ],
        ['gimi/plain/model.glb', model],
        ['gimi/plain/anim.glb', anim],
        ['gimi/plain/meta.json', meta({})],
      ]),
    ),
  );
  execFileSync(process.execPath, [MOTION_IMPORTER, raw, out], { encoding: 'utf8' });

  const index = JSON.parse(await readFile(path.join(out, 'index.json'), 'utf8'));
  const extras = async (row) => {
    const packed = gunzipSync(await readFile(path.join(out, row.file)));
    return JSON.parse(packed.subarray(20, 20 + packed.readUInt32LE(12)).toString('utf8')).extras;
  };
  const sample = await extras(index.characters.gimi.sample);
  assert.deepEqual(sample.props, PROPS);
  assert.deepEqual(sample.hold, HOLD);
  assert.deepEqual(sample.clips.map(({ name, hold }) => [name, hold]), [
    ['Idle', undefined],
    ['Attack', clipHold],
  ]);
  const plain = await extras(index.characters.gimi.plain);
  assert.equal(plain.props, undefined);
  assert.equal(plain.hold, undefined);
});

// orphans.mjs reads every staged original .glb.gz as a GLB, so a corrupt props record must fail the import.
test('rejects a props record that is not a GLB', async (t) => {
  const dir = await mkdtemp(path.join(tmpdir(), 'nahida-character-props-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const raw = path.join(dir, 'raw');
  await mkdir(raw, { recursive: true });

  await writeFile(
    path.join(raw, 'gimi-sample.bin.gz'),
    gzipSync(
      capture([
        ['gimi/sample/model.glb', modelGLB()],
        ['gimi/sample/props.glb', Buffer.from('captured props')],
        ['gimi/sample/meta.json', Buffer.from(JSON.stringify({ source: 'skowt.cc', name: 'Sample', hidden: [] }))],
      ]),
    ),
  );
  const result = spawnSync(process.execPath, [IMPORTER, raw, path.join(dir, 'out')], { encoding: 'utf8' });
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /gimi\/sample: invalid props\.glb: not a GLB/);
});
