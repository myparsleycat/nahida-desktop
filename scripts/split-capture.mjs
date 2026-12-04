import { mkdirSync, writeFileSync } from 'node:fs';
import path from 'node:path';
import { gzipSync } from 'node:zlib';

function writeRecords(records) {
  const parts = [];
  for (const { name, data } of records) {
    const nameBytes = Buffer.from(name, 'utf8');
    const header = Buffer.alloc(8);
    header.writeUInt32LE(nameBytes.length, 0);
    header.writeUInt32LE(data.length, 4);
    parts.push(header, nameBytes, data);
  }
  return gzipSync(Buffer.concat(parts), { level: 9 });
}

export function writeCaptureBatches(outDir, file, records) {
  const groups = new Map();
  for (const record of records) {
    const [group, ...rest] = record.name.split('/');
    if (!groups.has(group)) groups.set(group, []);
    groups.get(group).push({ name: rest.join('/'), data: record.data });
  }

  for (const [group, groupRecords] of groups) {
    const dir = path.join(outDir, 'batches', group === 'motion' ? 'motion' : 'original');
    mkdirSync(dir, { recursive: true });
    writeFileSync(path.join(dir, file), writeRecords(groupRecords));
    if (group === 'original') {
      const rawDir = path.join(outDir, 'raw-original');
      for (const record of groupRecords) {
        const target = path.join(rawDir, record.name);
        mkdirSync(path.dirname(target), { recursive: true });
        writeFileSync(target, record.data);
      }
    }
  }
  return [...groups.keys()];
}
