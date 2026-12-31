// See motion-skins.md for pinned dumps, folder aliases and incremental updates.
import { createHash, randomUUID } from 'node:crypto';
import { readFile, readdir, rename, rm, writeFile } from 'node:fs/promises';
import path from 'node:path';
import process from 'node:process';
import { isDeepStrictEqual, parseArgs } from 'node:util';
import { gunzipSync } from 'node:zlib';

import { parseGLB, readAccessor } from './character-gltf.mjs';

function readVertices(text) {
  const lines = text.split('\n');
  const count = Number(lines.find(line => line.startsWith('vertex count: '))?.split(':')[1]);
  const positions = new Float32Array(count * 3);
  const weights = new Float32Array(count * 4);
  const groups = new Uint16Array(count * 4);
  const sizes = { POSITION: 0, BLENDWEIGHTS: 0, BLENDINDICES: 0 };
  for (const line of lines) {
    if (!line.startsWith('vb0[')) continue;
    const colon = line.indexOf(':');
    const attribute = line.slice(line.indexOf(' ') + 1, colon);
    const semantic = attribute === 'BLENDWEIGHT' ? 'BLENDWEIGHTS' : attribute;
    if (!Object.hasOwn(sizes, semantic)) continue;
    const vertex = Number(line.slice(4, line.indexOf(']')));
    const values = line.slice(colon + 1).split(',').map(Number);
    const position = semantic === 'POSITION';
    if (vertex !== sizes[semantic]++ || values.some(v => !Number.isFinite(v)) ||
        (position ? values.length !== 3 : values.length > 4)) {
      throw new Error('Invalid vertex attribute: ' + line);
    }
    if (position) positions.set(values, vertex * 3);
    if (semantic === 'BLENDWEIGHTS') weights.set(values, vertex * 4);
    if (semantic === 'BLENDINDICES') {
      if (values.some(v => !Number.isInteger(v) || v < 0 || v > 65535)) throw new Error('Invalid group: ' + line);
      groups.set(values, vertex * 4);
      if (values.length === 1 && !sizes.BLENDWEIGHTS) weights[vertex * 4] = 1;
    }
  }
  if (count && sizes.POSITION === count && !sizes.BLENDINDICES && !sizes.BLENDWEIGHTS) return null;
  if (!count || sizes.POSITION !== count || sizes.BLENDINDICES !== count ||
      (sizes.BLENDWEIGHTS && sizes.BLENDWEIGHTS !== count)) throw new Error('Incomplete vertex dump');
  return { count, positions, weights, groups };
}

// The dump and GLB share vertex order, but the GLB mirrors X and quantizes normalized weights to bytes.
// Compare by joint rather than slot because the motion exporter sorts influences by weight.
function matchOrderedSkin(dump, positions, joints, weights, jointCount) {
  const used = new Set();
  const remaining = new Map();
  for (let vertex = 0; vertex < dump.count; vertex++) {
    const p = vertex * 3;
    const distance = Math.hypot(
      dump.positions[p] + positions[p],
      dump.positions[p + 1] - positions[p + 1],
      dump.positions[p + 2] - positions[p + 2],
    );
    if (!Number.isFinite(distance) || distance > 0.001) return null;

    remaining.clear();
    const start = vertex * 4;
    for (let i = start; i < start + 4; i++) {
      if (!dump.weights[i]) continue;
      const group = dump.groups[i];
      remaining.set(group, (remaining.get(group) ?? 0) + dump.weights[i]);
    }
    for (let i = start; i < start + 4; i++) {
      if (!weights[i]) continue;
      const group = joints[i];
      if (group >= jointCount || !remaining.has(group)) return null;
      remaining.set(group, remaining.get(group) - weights[i]);
      used.add(group);
    }
    for (const difference of remaining.values()) {
      if (Math.abs(difference) > 2 / 255) return null;
    }
  }
  if (!used.size) return null;
  return Array.from({ length: jointCount }, (_, i) => i).filter(i => !used.has(i));
}

const folderIds = {
  gimi: {
    TravelerBoy: 'aether',
    TravelerGirl: 'lumine',
    Mizuki: 'yumemizuki-mizuki',
    Heizou: 'shikanoin-heizou',
    XingqiuDefault: 'xingqiu',
  },
  srmi: {
    DanHengIL: 'dan-heng-imbibitor-lunae',
    DanHengPT: 'dan-heng-permansor-terrae',
    March7thPreservation: 'march-7th',
    March7thHunt: 'march-7th-the-hunt',
    SilverWolf999: 'silver-wolf-lv-999',
    Topaz: 'topaz-numby',
  },
};

function positionKey(positions, vertex, sign) {
  const i = vertex * 3;
  return [sign * positions[i], positions[i + 1], positions[i + 2]].map(x => Math.round(x * 1e4)).join(',');
}

function influences(groups, weights, vertex) {
  const result = [];
  for (let i = vertex * 4; i < vertex * 4 + 4; i++) {
    if (weights[i] > 0) result.push({ group: groups[i], weight: weights[i] });
  }
  return result.sort((a, b) => b.weight - a.weight);
}

// SRMI and some GIMI exports merge meshes, split vertices and reorder the joints.
function matchByPosition(dump, points) {
  const tolerance = 2 / 255;
  const evidence = new Map();
  let matches = 0;
  for (let vertex = 0; vertex < dump.count; vertex++) {
    const key = positionKey(dump.positions, vertex, -1);
    const candidates = points.get(key);
    if (!candidates) continue;
    const source = influences(dump.groups, dump.weights, vertex);
    const compatible = candidates.filter(target =>
      source.every(({ weight }, i) => Math.abs(weight - (target[i]?.weight ?? 0)) <= tolerance) &&
      (target[source.length]?.weight ?? 0) <= tolerance);
    if (!compatible.length) continue;
    matches++;
    for (const { group, weight } of source) {
      if (weight <= tolerance) continue;
      const joints = new Set();
      for (const target of compatible) {
        for (const joint of target) {
          if (Math.abs(joint.weight - weight) <= tolerance) joints.add(joint.group);
        }
      }
      if (joints.size !== 1) continue;
      const [joint] = joints;
      const previous = evidence.get(group);
      if (!previous) evidence.set(group, { key, joint, confirmed: false });
      else if (previous.joint !== joint) previous.joint = -1;
      else if (previous.key !== key) previous.confirmed = true;
    }
  }

  // Duplicate seam vertices count once. Leave ties, contradictions and isolated samples for runtime inference.
  if (matches * 2 < dump.count) return null;
  const joints = Array(Math.max(-1, ...evidence.keys()) + 1).fill(-1);
  for (const [group, row] of evidence) {
    if (row.confirmed) joints[group] = row.joint;
  }
  return joints.some(joint => joint >= 0) ? joints : null;
}

function draws(entries) {
  const result = new Map();
  for (const [id, { sha256, palettes }] of Object.entries(entries)) {
    for (const { hash, first, skin, missing = [], joints, rigid = false } of palettes) {
      for (const index of first) result.set(`${id}/${hash}/${index}`, { sha256, skin, missing, joints, rigid });
    }
  }
  return result;
}

const viewer = new URL('../internal/tools/model_viewer/', import.meta.url);
const { characters } = JSON.parse(await readFile(new URL('character_motion_index.json', viewer), 'utf8'));
const games = ['zzmi', 'srmi', 'gimi'];

async function readSkins(game) {
  try {
    return JSON.parse(await readFile(new URL(`${game}_motion_skins.json`, viewer), 'utf8'));
  } catch (error) {
    if (error.code !== 'ENOENT') throw error;
    return {};
  }
}

const { positionals, values } = parseArgs({
  allowPositionals: true,
  options: {
    status: { type: 'boolean' },
    character: { type: 'string', multiple: true },
    'allow-removals': { type: 'boolean' },
  },
});
const [game, root, directory] = positionals;
if (values.status) {
  if (positionals.length > 1 || (game !== undefined && !games.includes(game)) || values.character || values['allow-removals']) {
    throw new Error('Usage: node scripts/import-motion-skins.mjs --status [zzmi|srmi|gimi]');
  }
  for (const key of game ? [game] : games) {
    const skins = await readSkins(key);
    const motions = characters[key];
    const ids = Object.keys(motions);
    const missing = ids.filter(id => !skins[id]?.palettes.length);
    const stale = ids.filter(id => skins[id]?.palettes.length && skins[id].sha256 !== motions[id].sha256);
    const orphaned = Object.keys(skins).filter(id => !Object.hasOwn(motions, id));
    const mapped = ids.length - missing.length - stale.length;
    const coverage = ids.length ? (100 * mapped / ids.length).toFixed(1) : '0.0';
    console.log(`${key.toUpperCase()}  ${mapped}/${ids.length} mapped (${coverage}%)`);
    for (const [label, list] of Object.entries({ missing, stale, orphaned })) {
      if (list.length) console.log(`  ${label} (${list.length})  ${list.join(', ')}`);
    }
  }
  process.exit(0);
}
if (positionals.length !== 3 || !games.includes(game)) {
  throw new Error('Expected game (zzmi, srmi or gimi), PlayerCharacterData and motion directory paths');
}
const selected = new Set(values.character);
for (const id of selected) {
  if (!Object.hasOwn(characters[game], id)) throw new Error('Unknown motion: ' + id);
}
const existing = await readSkins(game);
const selectedFolders = new Set([...selected].map(id => id.replaceAll('-', '')));
const dumps = new Map();
for (const name of (await readdir(root)).sort()) {
  const base = game === 'gimi' ? name.replace(/CN$/, '') : name;
  const id = (folderIds[game]?.[base] ?? base).replaceAll('-', '').toLowerCase();
  if (game !== 'zzmi' && selected.size && !selectedFolders.has(id)) continue;
  const folder = path.join(root, name);
  const files = await readdir(folder);
  if (!files.includes('hash.json')) continue;
  for (const entry of JSON.parse(await readFile(path.join(folder, 'hash.json'), 'utf8'))) {
    if (!entry.position_vb || !entry.ib || !entry.object_indexes?.length) continue;
    if (game === 'gimi' && entry.blend_vb === '') continue;
    const file = files.find(f => f.endsWith('-vb0=' + entry.position_vb + '.txt'));
    if (!file) continue;
    const dump = readVertices(await readFile(path.join(folder, file), 'utf8'));
    if (!dump) continue;
    const key = game === 'zzmi' ? dump.count : id;
    if (!dumps.has(key)) dumps.set(key, []);
    dumps.get(key).push({ ...dump, hash: entry.ib, first: entry.object_indexes });
  }
}

const updates = {};
for (const [id, entry] of Object.entries(characters[game])) {
  if (selected.size && !selected.has(id)) continue;
  const candidates = dumps.get(id.replaceAll('-', '')) ?? [];
  if (game !== 'zzmi' && !candidates.length) {
    if (selected.size) throw new Error('No vertex dumps for ' + id);
    continue;
  }
  const packed = await readFile(path.join(directory, entry.file));
  if (createHash('sha256').update(packed).digest('hex') !== entry.sha256) throw new Error('Wrong motion: ' + id);
  const model = parseGLB(gunzipSync(packed));
  const { nodes, skins, meshes, accessors } = model.json;
  const palettes = new Map();
  const points = new Map();
  for (const { skin, mesh } of nodes) {
    if (skin == null || mesh == null) continue;
    const { POSITION, JOINTS_0, WEIGHTS_0 } = meshes[mesh].primitives[0].attributes;
    const count = accessors[POSITION].count;
    const positions = readAccessor(model, POSITION);
    const joints = readAccessor(model, JOINTS_0);
    const weights = readAccessor(model, WEIGHTS_0);
    if (game !== 'zzmi') {
      if (!points.has(skin)) points.set(skin, new Map());
      const vertices = points.get(skin);
      for (let v = 0; v < count; v++) {
        const key = positionKey(positions, v, 1);
        if (!vertices.has(key)) vertices.set(key, []);
        vertices.get(key).push(influences(joints, weights, v));
      }
    }
    if (game === 'srmi') continue;
    for (const dump of game === 'zzmi' ? dumps.get(count) ?? [] : candidates) {
      if (dump.count !== count) continue;
      const missing = matchOrderedSkin(dump, positions, joints, weights, skins[skin].joints.length);
      if (!missing) continue;
      const { hash, first } = dump;
      const palette = { hash, first, skin };
      if (game === 'zzmi' && skins[skin].joints.length === 1) palette.rigid = true;
      if (missing.length) palette.missing = missing;
      const previous = palettes.get(hash);
      if (previous) {
        if (previous.skin !== skin) throw new Error('Conflicting skin: ' + id + '/' + hash);
        palette.first = [...new Set([...previous.first, ...first])];
      }
      palettes.set(hash, palette);
    }
  }
  for (const dump of candidates) {
    const { hash, first } = dump;
    if (game === 'gimi' && palettes.has(hash)) continue;
    for (const [skin, vertices] of points) {
      const joints = matchByPosition(dump, vertices);
      if (!joints) continue;
      if (palettes.has(hash)) throw new Error('Conflicting skin: ' + id + '/' + hash);
      palettes.set(hash, { hash, first, skin, joints });
    }
  }
  if (!palettes.size) {
    if (selected.size) throw new Error('No matching draws for ' + id);
    continue;
  }
  const previous = existing[id];
  const retained = [];
  if (selected.size && !values['allow-removals'] && previous?.sha256 === entry.sha256) {
    // The viewer treats first indices of one palette as aliases of the same draw.
    for (const old of previous.palettes) {
      const next = palettes.get(old.hash);
      retained.push(next ?? old);
      if (!next) continue;
      palettes.delete(old.hash);
      const { first, ...mapping } = old;
      const { first: added, ...updated } = next;
      // Joint count is a property of the same GLB skin, absent from older indexes.
      if (updated.rigid && mapping.rigid === undefined) mapping.rigid = true;
      if (isDeepStrictEqual(mapping, updated)) next.first = [...new Set([...first, ...added])].sort((a, b) => a - b);
    }
  }
  updates[id] = { sha256: entry.sha256, palettes: [...retained, ...palettes.values()] };
}

const output = selected.size ? { ...existing, ...updates } : updates;
const before = draws(existing);
const after = draws(output);
let removed = false;
for (const [key, old] of before) {
  const next = after.get(key);
  if (!next) {
    console.log('Removed', key, 'skin', old.skin);
    removed = true;
  } else if (!isDeepStrictEqual(old, next)) {
    console.log('Changed', key, old, '->', next);
    if ((!old.joints && next.joints) || next.missing.some(group => !old.missing.includes(group)) ||
        old.joints?.some((joint, group) => joint >= 0 && !(next.joints?.[group] >= 0))) removed = true;
  }
}
for (const [key, next] of after) {
  if (!before.has(key)) console.log('Added', key, 'skin', next.skin);
}
if (!after.size) throw new Error('No draws matched. Check the vertex dumps and motion files.');
if (removed && !values['allow-removals']) {
  throw new Error('Existing draws or groups would be lost. Review the changes and rerun with --allow-removals.');
}
if (!isDeepStrictEqual(existing, output)) {
  const file = new URL(`${game}_motion_skins.json`, viewer);
  const temporary = new URL(`${game}_motion_skins.${randomUUID()}.tmp`, viewer);
  const sorted = Object.fromEntries(Object.keys(output).sort().map(id => [id, output[id]]));
  try {
    await writeFile(temporary, JSON.stringify(sorted, null, 2) + '\n');
    await rename(temporary, file);
  } finally {
    await rm(temporary, { force: true });
  }
}
console.log('Matched', Object.keys(updates).length, game.toUpperCase(), 'motions');
