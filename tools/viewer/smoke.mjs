/**
 * Smoke-test the viewer against frames produced by a running container.
 *
 * The point of this file is the LAST assertion. Checking that the page loaded
 * and that the GeoJSON parsed proves only that bytes arrived; a valid
 * FeatureCollection renders to a blank map if the colours, the geometry or
 * the projection are wrong. So it reads pixels back out of Leaflet's canvas
 * and requires that radar colours actually landed on it.
 *
 * Usage: node tools/viewer/smoke.mjs <viewer-url> <screenshot-path>
 */
import { chromium } from 'playwright';

const URL = process.argv[2] ?? 'http://127.0.0.1:8931/';
const SHOT = process.argv[3] ?? 'viewer-smoke.png';
const MIN_PAINTED_PIXELS = 500;

const fail = (msg) => { console.error(`FAIL: ${msg}`); process.exitCode = 1; };
const ok = (msg) => console.log(`  ok  ${msg}`);

const browser = await chromium.launch();
const page = await browser.newPage({ viewportSize: { width: 1280, height: 900 } });
const errors = [];
page.on('pageerror', (e) => errors.push(e.message));

await page.goto(URL);
try {
  await page.waitForFunction(() => window._ready === true, null, { timeout: 300000 });
  ok('viewer loaded every frame');
} catch {
  fail('viewer never became ready');
  await browser.close();
  process.exit(1);
}

const meta = await page.evaluate(async () => (await (await fetch('frames/frames.json')).json()));
if (meta.frames.length < 1) fail('manifest carries no frames'); else ok(`${meta.frames.length} frame(s) in the manifest`);

const features = await page.evaluate(async () => {
  const m = await (await fetch('frames/frames.json')).json();
  const gj = await (await fetch(`frames/${m.frames[0].file}`)).json();
  return { type: gj.type, count: gj.features.length,
           bands: [...new Set(gj.features.map(f => f.properties.dbz_min))].sort((a, b) => a - b) };
});
if (features.type !== 'FeatureCollection') fail(`frame is ${features.type}, not a FeatureCollection`);
else if (features.count < 1) fail('frame carries no features -- nothing to draw');
else ok(`${features.count} features, bands ${features.bands.join(',')} dBZ`);

// Did it actually PAINT? Leaflet's canvas renderer draws the polygons into a
// canvas in the overlay pane; anything non-transparent there came from the
// radar data, because the basemap tiles live in a different pane.
await page.waitForTimeout(3000);
const painted = await page.evaluate(() => {
  const canvas = document.querySelector('.leaflet-overlay-pane canvas');
  if (!canvas) return -1;
  const { data } = canvas.getContext('2d').getImageData(0, 0, canvas.width, canvas.height);
  let n = 0;
  for (let i = 3; i < data.length; i += 4) if (data[i] > 0) n++;
  return n;
});
if (painted < 0) fail('no Leaflet canvas -- the page is not using the canvas renderer');
else if (painted < MIN_PAINTED_PIXELS) fail(`only ${painted} painted pixels; the map is effectively blank`);
else ok(`${painted.toLocaleString()} painted pixels on the overlay canvas`);

if (errors.length) fail(`page errors: ${errors.join('; ')}`); else ok('no page errors');

await page.screenshot({ path: SHOT });
console.log(`  screenshot -> ${SHOT}`);
await browser.close();
