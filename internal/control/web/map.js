const SVG_NS = 'http://www.w3.org/2000/svg';
const ORBIT_RADIUS = 112;
const SHIP_SCALE = { courier: 0.75, frigate: 1, freighter: 1.1, liner: 1.25, 'bulk-hauler': 1.45 };

const DENIAL_REASONS = {
  alliance_mismatch: 'that station only accepts its own alliance',
  ship_too_long: 'the ship is too long for every bay',
  ship_too_heavy: 'the ship is too heavy for every bay',
  collar_incompatible: 'no bay has a matching docking collar',
  hazmat_not_rated: 'no bay is rated for that cargo',
  no_compatible_bay: 'no single bay meets every requirement',
  station_full: 'every suitable bay is taken',
  passenger_capacity: 'there is no room for that many passengers',
  cargo_capacity: 'there is no room for that much cargo',
};

const OUTCOMES = {
  landed: 'Landed safely.',
  denied: 'Clearance denied',
  expired: 'You arrived too late. The clearance had expired.',
  bumped: 'A mayday took your bay.',
  refused: 'The station refused the landing.',
  failed: 'Something broke on the way in.',
};

const SETBACKS = {
  denied: 'Denied',
  expired: 'Too late',
  bumped: 'Bumped by a mayday',
  refused: 'Refused',
  failed: 'Failed',
};

let options; // stations and form choices, loaded once
let state; // the latest poll
let clockSkew = 0; // server time minus browser time, in ms
let lastContact = 0;
const stationNodes = {};
const shipNodes = {};

const $ = (selector) => document.querySelector(selector);
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const serverNow = () => Date.now() + clockSkew;
const allianceClass = (alliance) => (['helion', 'meridian'].includes(alliance) ? alliance : 'neutral');
const traceURL = (id) => options.trace_url + encodeURIComponent(id);
const isDocked = (ship) => ['docked', 'servicing'].includes(ship.phase);

function svg(tag, attributes = {}, text = '') {
  const node = document.createElementNS(SVG_NS, tag);
  for (const [name, value] of Object.entries(attributes)) node.setAttribute(name, value);
  node.textContent = text;
  return node;
}

function html(tag, text = '') {
  const node = document.createElement(tag);
  node.textContent = text;
  return node;
}

function traceLink(id, text) {
  const link = html('a', text);
  link.href = traceURL(id);
  link.target = '_blank';
  link.rel = 'noopener';
  return link;
}

// The generator is seeded so the stars are the same on every visit.
function drawStars() {
  let seed = 11;
  const random = () => {
    seed = (seed * 16807) % 2147483647;
    return seed / 2147483647;
  };
  for (let i = 0; i < 130; i++) {
    const star = { cx: random() * 1000, cy: random() * 720, r: 0.4 + random() * 0.9 };
    $('#stars').append(svg('circle', { ...star, fill: '#c9d8e6', opacity: 0.15 + random() * 0.45 }));
  }
}

function drawStations() {
  for (const station of options.stations) {
    const x = station.x * 10;
    const y = station.y * 7.2;
    const group = svg('g', {
      class: `station ${allianceClass(station.alliance)}`,
      transform: `translate(${x} ${y})`,
    });
    const bays = svg('g');
    group.append(
      svg('circle', { class: 'zone', r: ORBIT_RADIUS }),
      bays,
      svg('text', { y: 52 }, station.name),
      svg('text', { class: 'sub', y: 68 }, station.scenario_only ? 'Scenarios only' : ''),
    );
    $('#stations').append(group);
    stationNodes[station.id] = { x, y, group, bays, slots: {} };
  }
}

function createBays(node, bays) {
  const width = 38;
  const gap = 6;
  const total = bays.length * width + (bays.length - 1) * gap;
  node.bays.append(
    svg('rect', { class: 'hull', x: -total / 2 - 9, y: -26, width: total + 18, height: 52, rx: 9 }),
  );
  bays.forEach((bay, i) => {
    const x = -total / 2 + i * (width + gap);
    const middle = x + width / 2;
    const box = svg('rect', { class: 'bay', x, y: -18, width, height: 36, rx: 4 });
    const tooltip = svg('title');
    box.append(tooltip);
    node.bays.append(box, svg('text', { class: 'bayname', x: middle, y: 15 }, bay.id));
    node.slots[bay.id] = { x: node.x + middle, y: node.y - 6, box, tooltip };
  });
}

function updateBays(station) {
  const node = stationNodes[station.id];
  if (!node) return;
  if (!node.bays.hasChildNodes()) createBays(node, station.bays);
  for (const bay of station.bays) {
    const slot = node.slots[bay.id];
    slot.box.setAttribute('class', `bay ${bay.state}`);
    slot.tooltip.textContent = bay.ship ? `${bay.id}: ${bay.ship}, ${bay.state}` : `${bay.id}: free`;
  }
}

function createShip(id) {
  const link = svg('a', { class: 'ship', target: '_blank', rel: 'noopener', tabindex: 0 });
  const hull = svg('g');
  const name = svg('text', { x: 17, y: -1 });
  const note = svg('text', { class: 'note', x: 17, y: 13 });
  hull.append(svg('path', { d: 'M11 0L-8 7L-4 0L-8 -7Z' }));
  link.append(svg('circle', { class: 'halo', r: 19 }), hull, name, note);
  $('#ships').append(link);
  shipNodes[id] = { link, hull, name, note, x: null, y: null, heading: 0 };
  return shipNodes[id];
}

// Each ship keeps its own bearing, spread evenly so labels stay apart.
function bearing(id) {
  const index = state.ships.findIndex((ship) => ship.id === id);
  return (index / state.ships.length) * 2 * Math.PI;
}

// Where a ship waits outside a station.
function orbit(id, station) {
  const angle = bearing(id);
  return { x: station.x + Math.cos(angle) * ORBIT_RADIUS, y: station.y + Math.sin(angle) * ORBIT_RADIUS };
}

// Where a ship circles when it has nowhere to be.
function drift(id) {
  const angle = bearing(id) + serverNow() / 40000;
  return { x: 490 + Math.cos(angle) * 430, y: 350 + Math.sin(angle) * 310 };
}

function targetPosition(ship) {
  const station = stationNodes[ship.station_id];
  if (!station) return drift(ship.id);
  const start = orbit(ship.id, station);
  const slot = station.slots[ship.bay_id];
  if (!slot) return start;
  if (ship.phase === 'landing' || isDocked(ship)) return slot;
  if (ship.phase !== 'approaching') return start;
  const elapsed = (serverNow() - Date.parse(ship.phase_since)) / 1000;
  const progress = Math.min(1, elapsed / (ship.phase_s || 1)) * 0.92; // stop just short until it lands
  return { x: start.x + (slot.x - start.x) * progress, y: start.y + (slot.y - start.y) * progress };
}

// The short label under a ship, and how to style it.
function shipNote(ship) {
  if (ship.phase === 'approaching') {
    const left = (Date.parse(ship.expires_at) - serverNow()) / 1000;
    if (left <= 0) return ['Clearance expired', 'urgent'];
    return [`Clearance ${Math.ceil(left)}s`, left < 5 ? 'urgent' : ''];
  }
  const justChanged = serverNow() - Date.parse(ship.phase_since) < 4000;
  const setback = SETBACKS[ship.last_outcome];
  if (setback && justChanged && ['transit', 'holding'].includes(ship.phase)) return [setback, 'urgent'];
  if (ship.phase === 'holding') return ['Waiting to retry', ''];
  if (ship.phase === 'requesting') return ['Requesting clearance', ''];
  if (ship.phase === 'landing') return ['Landing', 'good'];
  return ['', ''];
}

function describeActivity(ship) {
  const station = options.stations.find((s) => s.id === ship.station_id)?.name;
  const activities = {
    transit: 'In transit',
    idle: 'Ready to charter',
    requesting: `Asking ${station} for a bay`,
    approaching: `Approaching ${station}, bay ${ship.bay_id}`,
    landing: `Landing at ${station}`,
    docked: `Docked at ${station}`,
    servicing: `Refuelling and customs at ${station}`,
    holding: `Waiting to retry ${station}`,
  };
  return activities[ship.phase] || 'Unknown';
}

// Moves a ship a little closer to where it should be, once per animation frame.
function moveShip(ship) {
  const node = shipNodes[ship.id] || createShip(ship.id);
  node.link.style.display = ship.phase === 'idle' ? 'none' : '';
  if (ship.phase === 'idle') return;

  const target = targetPosition(ship);
  node.x ??= target.x;
  node.y ??= target.y;
  const dx = target.x - node.x;
  const dy = target.y - node.y;
  node.x += dx * 0.06;
  node.y += dy * 0.06;
  if (Math.hypot(dx, dy) > 1.5) node.heading = (Math.atan2(dy, dx) * 180) / Math.PI;
  node.link.setAttribute('transform', `translate(${node.x.toFixed(1)} ${node.y.toFixed(1)})`);
  node.hull.setAttribute(
    'transform',
    `rotate(${node.heading.toFixed(0)}) scale(${SHIP_SCALE[ship.class] || 1})`,
  );

  const [text, tone] = shipNote(ship);
  node.name.textContent = isDocked(ship) ? '' : ship.name;
  node.note.textContent = text;
  node.note.setAttribute('class', `note ${tone}`);
}

function animate() {
  state?.ships.forEach(moveShip);
  requestAnimationFrame(animate);
}

function updateShips() {
  const present = new Set(state.ships.map((ship) => ship.id));
  for (const id of Object.keys(shipNodes)) {
    if (present.has(id)) continue;
    shipNodes[id].link.remove();
    delete shipNodes[id];
  }
  for (const ship of state.ships) {
    const link = shipNodes[ship.id]?.link;
    if (!link) continue;
    const inDistress = ship.mayday && ship.phase !== 'transit';
    link.setAttribute('class', `ship ${allianceClass(ship.alliance)}${inDistress ? ' mayday' : ''}`);
    link.setAttribute('aria-label', `${ship.name}. ${describeActivity(ship)}. Open trace`);
    if (ship.trace_id) link.setAttribute('href', traceURL(ship.trace_id));
  }
}

function createFleetRow(id) {
  const row = html('li');
  row.dataset.id = id;
  row.append(html('i'), html('span'), html('small'));
  $('#fleet').append(row);
  return row;
}

function updateFleetList() {
  const flying = state.ships.filter((ship) => ship.phase !== 'idle');
  const rows = new Map([...$('#fleet').children].map((row) => [row.dataset.id, row]));
  for (const ship of flying) {
    const row = rows.get(ship.id) || createFleetRow(ship.id);
    rows.delete(ship.id);
    row.className = allianceClass(ship.alliance);
    row.querySelector('span').textContent = ship.name + (ship.mayday ? ' (mayday)' : '');
    row.querySelector('small').textContent = describeActivity(ship);
    if (ship.trace_id) {
      const link = traceLink(ship.trace_id, 'Trace');
      const current = row.querySelector('a');
      if (!current) row.append(link);
      else current.href = link.href;
      row.querySelector('a').setAttribute('aria-label', `Trace for ${ship.name}`);
    }
  }
  for (const row of rows.values()) row.remove();
}

function render() {
  const reporting = new Set(state.stations.map((station) => station.id));
  for (const [id, node] of Object.entries(stationNodes)) {
    node.group.classList.toggle('silent', !reporting.has(id));
  }
  state.stations.forEach(updateBays);
  updateShips();
  updateFleetList();

  const storm = state.weather === 'storm';
  $('#notice').className = storm ? 'storm' : '';
  $('#notice').textContent = storm
    ? 'Solar storm: messages are being delayed and lost'
    : 'Skies clear. Select a ship to open its trace.';
}

async function fetchJSON(url, init) {
  const response = await fetch(url, init);
  if (!response.ok) throw new Error(`${url}: ${response.status}`);
  return response.json();
}

async function poll() {
  for (;;) {
    try {
      state = await fetchJSON('/api/state');
      clockSkew = Date.parse(state.now) - Date.now();
      lastContact = Date.now();
      render();
    } catch {
      if (Date.now() - lastContact > 3000) {
        $('#notice').textContent = 'Lost contact with traffic control. Retrying.';
      }
    }
    await sleep(500);
  }
}

const showResult = (...nodes) => $('#result').replaceChildren(...nodes);
const showMessage = (text) => showResult(html('p', text));

function showOutcome(flight) {
  let text = OUTCOMES[flight.outcome] || flight.outcome;
  if (flight.outcome === 'denied') {
    const why = (flight.reasons || []).map((reason) => DENIAL_REASONS[reason] || reason);
    text = `${text}: ${why.join(', and ')}.`;
  }
  showResult(html('p', text), traceLink(flight.trace_id, 'Open your trace'));
}

// Reports on a booked flight until it is over.
async function followFlight(id) {
  for (;;) {
    const response = await fetch(`/api/flights/${encodeURIComponent(id)}`).catch(() => null);
    if (response?.status === 404) return showMessage('That flight is no longer on record.');
    const flight = response?.ok ? await response.json() : null;
    if (flight?.state === 'done') return showOutcome(flight);
    if (flight?.state === 'flying') showMessage('Under way. Watch the map.');
    if (flight?.state === 'queued') {
      showMessage(
        flight.ahead
          ? `All charter ships are out. ${flight.ahead} ahead of you.`
          : 'Waiting for a charter ship.',
      );
    }
    await sleep(700);
  }
}

async function bookFlight(fields) {
  const order = Object.fromEntries(new FormData($('#fly')));
  order.cargo_mass_t = Number(order.cargo_mass_t);
  order.passengers = Number(order.passengers);
  order.mayday = fields.mayday.checked;
  const response = await fetch('/api/flights', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(order),
  });
  const reply = await response.json();
  if (response.ok) await followFlight(reply.order_id);
  else showMessage(reply.message);
}

function setUpForm() {
  const form = $('#fly');
  const fields = form.elements;
  const title = (id) => id[0].toUpperCase() + id.slice(1).replace('-', ' ');
  const fill = (name, choices) => {
    for (const [value, text] of choices) fields[name].append(new Option(text, value));
  };
  const destinations = options.stations.filter((station) => !station.scenario_only);
  fill(
    'class',
    options.hulls.map((hull) => [hull.class, title(hull.class)]),
  );
  fill(
    'station_id',
    destinations.map((station) => [station.id, station.name]),
  );
  fill(
    'alliance',
    options.alliances.map((alliance) => [alliance.id, alliance.name]),
  );
  fill(
    'firmware',
    options.firmwares.map((version) => [version, version]),
  );
  fill(
    'cargo_type',
    options.cargoes.map((cargo) => [cargo.name, title(cargo.name)]),
  );

  const limit = (field, max) => {
    field.max = max;
    if (Number(field.value) > max) field.value = max;
  };
  const applyLimits = () => {
    const hull = options.hulls.find((h) => h.class === fields.class.value);
    limit(fields.cargo_mass_t, hull.cargo_capacity_t);
    limit(fields.passengers, hull.passenger_capacity);
  };
  fields.class.addEventListener('change', applyLimits);
  applyLimits();

  form.addEventListener('submit', async (event) => {
    event.preventDefault();
    const button = form.querySelector('button');
    button.disabled = true;
    try {
      await bookFlight(fields);
    } catch {
      showMessage('Traffic control did not answer. Try again.');
    }
    button.disabled = false;
  });
}

async function start() {
  while (!options) {
    options = await fetchJSON('/api/options').catch(() => null);
    if (!options) await sleep(1000);
  }
  drawStars();
  drawStations();
  setUpForm();
  poll();
  animate();
}

start();
