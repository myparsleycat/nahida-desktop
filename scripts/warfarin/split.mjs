// Splits combined per-character capture streams into the importer batch format.
//
//   bun scripts/warfarin/split.mjs
//
// Reads  work/incoming/efmi-<slug>.bin.gz        (records prefixed motion/ or original/)
// Writes work/batches/motion/efmi-<slug>.bin.gz   efmi/<slug>/{model.glb,clips/*.glb,meta.json}
//        work/batches/original/efmi-<slug>.bin.gz efmi/<slug>/{model.glb,textures/*,meta.json}
//        work/raw-original/efmi/<slug>/...        extracted original files

import { readFileSync, readdirSync } from 'node:fs';
import { gunzipSync } from 'node:zlib';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { writeCaptureBatches } from '../split-capture.mjs';

const ROOT = fileURLToPath(new URL('.', import.meta.url));
const IN = path.join(ROOT, 'work', 'incoming');
const OUT = path.join(ROOT, 'work');

function readRecords(file) {
  const buf = gunzipSync(readFileSync(file));
  const records = [];
  let offset = 0;
  while (offset < buf.length) {
    const nameLen = buf.readUInt32LE(offset);
    const dataLen = buf.readUInt32LE(offset + 4);
    offset += 8;
    const name = buf.toString('utf8', offset, offset + nameLen);
    offset += nameLen;
    records.push({ name, data: Buffer.from(buf.subarray(offset, offset + dataLen)) });
    offset += dataLen;
  }
  return records;
}

for (const file of readdirSync(IN).filter((f) => f.endsWith('.bin.gz')).sort()) {
  const records = readRecords(path.join(IN, file));
  console.log(file, writeCaptureBatches(OUT, file, records).join(','));
}
