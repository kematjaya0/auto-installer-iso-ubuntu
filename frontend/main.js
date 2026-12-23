'use strict';

// Semua teks dari perangkat, laporan, dan file dimasukkan lewat textContent.

const $ = (id) => document.getElementById(id);
const api = () => window.go.main.App;

const textFields = ['Hostname', 'Username', 'Password', 'Timezone'];
const sizeFields = ['RootGB', 'SwapGB', 'VarGB'];
const checkFields = ['SSHPassword', 'Docker', 'Tailscale'];
const errorFields = ['ISO', 'Device', ...textFields, 'SSHKeyPath', ...sizeFields, 'ExtraPackages'];

const stages = {
  check: 'Mengambil daftar checksum resmi',
  iso: 'Memeriksa checksum ISO',
  prepare: 'Menyiapkan konfigurasi',
  build: 'Membuat ISO',
  checksum: 'Menghitung checksum ISO hasil',
  auth: 'Menunggu izin administrator',
  write: 'Menulis ke USB',
  verify: 'Memverifikasi isi USB',
};

const reportStatuses = {
  'BERHASIL': 'Instalasi berhasil.',
  'DIBATALKAN': 'Instalasi dibatalkan sebelum SSD disentuh. Perbaiki baris [GAGAL].',
  'INSTALASI DIMULAI': 'Instalasi dimulai tetapi tidak selesai.',
  'SUDAH TERPASANG': 'PC sudah terpasang, tidak ada yang diubah.',
};

let devices = [];
let busy = false;
let cancelling = false;
let stage = '';
let announced = '';

function element(tag, text) {
  const e = document.createElement(tag);
  e.textContent = text;
  return e;
}

const sentence = (s) => (s ? s[0].toUpperCase() + s.slice(1) : '');

const formatSize = (bytes) =>
  (bytes / 1e9).toLocaleString('id-ID', { minimumFractionDigits: 1, maximumFractionDigits: 1 }) + ' GB';

const deviceKey = (d) => [d.path, d.serial, d.size].join('\n');

const selectedDevice = () => devices.find((d) => deviceKey(d) === $('Device').value);

// Isian

function sizeValue(id) {
  const raw = $(id).value.trim();
  // Selain bilangan bulat dikirim -1 supaya Go menolaknya di kolomnya.
  return /^\d{1,7}$/.test(raw) ? Number(raw) : -1;
}

function readForm() {
  const form = {};
  for (const id of textFields) form[id] = $(id).value;
  for (const id of sizeFields) form[id] = sizeValue(id);
  for (const id of checkFields) form[id] = $(id).checked;
  form.SSHKeyPath = $('SSHKeyPath').value;
  form.ExtraPackages = $('ExtraPackages').value.split(/\s+/).filter(Boolean);
  return form;
}

// Password tidak pernah datang dari Go, jadi yang sudah diketik dibiarkan.
function fillForm(config) {
  for (const id of textFields) if (id !== 'Password') $(id).value = config[id];
  for (const id of sizeFields) $(id).value = config[id];
  for (const id of checkFields) $(id).checked = config[id];
  selectKey(config.SSHKeyPath);
  $('ExtraPackages').value = config.ExtraPackages.join(' ');
  updateMinSSD();
}

function updateMinSSD() {
  const sizes = sizeFields.map(sizeValue);
  $('min-ssd').textContent = sizes.some((n) => n < 0)
    ? 'Isi ketiga ukuran dengan bilangan bulat.'
    : `SSD minimal ${4 + sizes[0] + sizes[1] + sizes[2]} GiB (termasuk 4 GiB untuk /boot dan EFI).`;
}

function addKey(path) {
  const select = $('SSHKeyPath');
  if (![...select.options].some((o) => o.value === path)) {
    const option = element('option', path);
    option.value = path;
    select.append(option);
  }
}

function selectKey(path) {
  if (path) addKey(path);
  $('SSHKeyPath').value = path;
}

// Kesalahan

function setError(id, message) {
  $(id + '-error').textContent = message;
  if (message) $(id).setAttribute('aria-invalid', 'true');
  else $(id).removeAttribute('aria-invalid');
}

function clearErrors() {
  for (const id of errorFields) setError(id, '');
}

function showFieldErrors(fields) {
  clearErrors();
  for (const f of fields) if (errorFields.includes(f.field)) setError(f.field, f.message);
  const first = errorFields.find((id) => $(id).hasAttribute('aria-invalid'));
  showOutcome(false, `Periksa ${fields.length} isian yang ditandai.`);
  if (first) $(first).focus();
}

function showOutcome(ok, title, ...body) {
  const box = $('outcome');
  box.className = ok ? 'good' : 'bad';
  box.replaceChildren(element('strong', title),
    ...body.filter(Boolean).map((b) => (typeof b === 'string' ? element('p', b) : b)));
  box.scrollTop = 0;
}

function clearOutcome() {
  $('outcome').replaceChildren();
}

const unexpected = (err) => sentence(String((err && err.message) || err));

// Perangkat dan kunci

function describeDevice() {
  const d = selectedDevice();
  let text = '';
  if (d) {
    text = `${d.model || 'Tanpa model'}, ${formatSize(d.size)}, ` +
      (d.labels.length ? `label ${d.labels.join(', ')}` : 'tanpa label');
  } else if (!devices.length) {
    text = 'Tidak ada USB. Pasang USB lalu tekan Muat ulang.';
  }
  $('Device-info').textContent = text;
}

async function loadDevices() {
  const previous = $('Device').value;
  let result;
  try {
    result = await api().ListDevices();
  } catch (err) {
    result = { devices: [], error: unexpected(err) };
  }
  devices = result.devices;
  const placeholder = element('option', devices.length ? 'Pilih USB' : 'Tidak ada USB');
  placeholder.value = '';
  $('Device').replaceChildren(placeholder, ...devices.map((d) => {
    const option = element('option', `${d.model || d.path} · ${formatSize(d.size)} · ${d.path}`);
    option.value = deviceKey(d);
    return option;
  }));
  $('Device').value = devices.some((d) => deviceKey(d) === previous) ? previous : '';
  describeDevice();
  setError('Device', result.error ? 'Daftar USB tidak bisa dibaca: ' + result.error : '');
}

async function pickInto(method, id, apply) {
  try {
    const result = await api()[method]();
    if (result.error) setError(id, sentence(result.error));
    else if (result.path) {
      setError(id, '');
      apply(result.path);
    }
  } catch (err) {
    setError(id, unexpected(err));
  }
}

// Pekerjaan panjang

function setBusy(on) {
  busy = on;
  cancelling = false;
  stage = '';
  announced = '';
  $('form').disabled = on;
  $('save-iso').disabled = on;
  $('write-usb').disabled = on;
  $('cancel').hidden = !on;
  $('cancel').disabled = false;
  $('progress-box').hidden = !on;
  $('announce').textContent = '';
}

function announce(text) {
  if (text !== announced) $('announce').textContent = announced = text;
}

function showProgress({ stage: name, done, total }) {
  if (!busy) return;
  stage = name;
  if (cancelling) return;
  const title = stages[name] || name;
  const bar = $('progress');
  if (total > 0) {
    const percent = Math.floor((done / total) * 100);
    bar.max = total;
    bar.value = done;
    $('progress-text').textContent = `${title}: ${percent}%, ${formatSize(done)} dari ${formatSize(total)}`;
    // Diumumkan per seperempat saja supaya pembaca layar tidak cerewet.
    const step = Math.floor(percent / 25) * 25;
    announce(step ? `${title} ${step} persen` : title);
  } else {
    bar.removeAttribute('value');
    $('progress-text').textContent = title + '…';
    announce(title);
  }
}

// runJob mengunci form selama work berjalan. work mengembalikan fungsi yang
// menampilkan hasilnya sesudah form terbuka lagi.
async function runJob(button, title, work) {
  if (busy) return;
  clearOutcome();
  clearErrors();
  setBusy(true);
  $('progress').removeAttribute('value');
  $('progress-text').textContent = title + '…';
  $('cancel').focus();
  let show;
  try {
    show = await work();
  } finally {
    setBusy(false);
    button.focus({ preventScroll: true });
  }
  if (show) await show();
}

function cancelJob() {
  cancelling = true;
  $('cancel').disabled = true;
  const text = stage === 'auth'
    ? 'Membatalkan. Tutup juga dialog izin administrator.'
    : 'Membatalkan…';
  $('progress-text').textContent = text;
  $('progress').removeAttribute('value');
  announce(text);
  api().Cancel();
}

const verifyISO = () => runJob($('verify-iso'), 'Memeriksa ISO', async () => {
  try {
    const r = await api().VerifyISO($('ISO').value);
    return () => {
      if (r.ok) showOutcome(true, 'ISO cocok dengan rilis resmi Ubuntu.');
      else if (r.fields.length) showFieldErrors(r.fields);
      else if (r.cancelled) showOutcome(false, 'Pemeriksaan ISO dibatalkan.');
      else showOutcome(false, 'ISO tidak lolos pemeriksaan.', sentence(r.error));
    };
  } catch (err) {
    return () => showOutcome(false, 'ISO tidak bisa diperiksa.', unexpected(err));
  }
});

const saveISO = () => runJob($('save-iso'), 'Membuat ISO', async () => {
  try {
    const r = await api().SaveISO(readForm(), $('ISO').value);
    return () => {
      if (r.ok) {
        showOutcome(true, 'ISO disimpan.', r.path,
          'ISO ini memuat hash password server, jangan dibagikan. PC yang di-boot dengannya akan dihapus SSD-nya.');
      } else if (r.fields.length) showFieldErrors(r.fields);
      else if (r.cancelled) { if (r.error) showOutcome(false, 'Dibatalkan. ISO tidak dibuat.'); }
      else showOutcome(false, 'ISO tidak dibuat.', sentence(r.error));
    };
  } catch (err) {
    return () => showOutcome(false, 'ISO tidak dibuat.', unexpected(err));
  }
});

function writeSucceeded() {
  const steps = document.createElement('ol');
  steps.append(...[
    'Lepas USB dari komputer ini.',
    'Boot PC target dari USB ini (mode UEFI).',
    'Tunggu sampai PC mati sendiri.',
    'Pasang USB di komputer ini lagi, lalu tekan Baca laporan.',
  ].map((s) => element('li', s)));
  showOutcome(true, 'USB siap.', steps,
    'USB ini memuat hash password server. Jaga seperti password, dan hapus isinya kalau sudah tidak dipakai.');
}

const writeUSB = (device, confirmation) => runJob($('write-usb'), 'Menyiapkan penulisan', async () => {
  let show;
  try {
    const r = await api().WriteUSB(readForm(), $('ISO').value, device, confirmation);
    show = () => {
      if (r.ok) writeSucceeded();
      else if (r.fields.length) showFieldErrors(r.fields);
      else if (r.usbChanged) {
        showOutcome(false, 'USB belum bisa dipakai, tulis ulang.',
          r.cancelled ? 'Penulisan dibatalkan di tengah jalan.'
            // Judul di atas sudah menyebutnya.
            : sentence(r.error.replace(', USB belum bisa dipakai, tulis ulang', '')));
      } else if (r.cancelled) showOutcome(false, 'Dibatalkan. USB tidak diubah.');
      else showOutcome(false, 'USB tidak diubah.', sentence(r.error));
    };
  } catch (err) {
    show = () => showOutcome(false, 'Keadaan USB tidak pasti, tulis ulang sebelum dipakai.', unexpected(err));
  }
  // Label dan isi USB bisa sudah berubah.
  return async () => {
    await loadDevices();
    show();
  };
});

const readReport = () => runJob($('read-report'), 'Membaca laporan', async () => {
  $('report').hidden = true;
  let r;
  try {
    r = await api().ReadReport();
  } catch (err) {
    r = { error: unexpected(err) };
  }
  return () => {
    if (!r.ok) {
      showOutcome(false, r.cancelled ? 'Membaca laporan dibatalkan.' : 'Laporan tidak terbaca.',
        r.cancelled ? '' : sentence(r.error));
      return;
    }
    $('report-status').textContent = reportStatuses[r.status] || 'Status laporan tidak dikenal.';
    $('report-warning').textContent = sentence(r.warning);
    $('report-text').textContent = r.text;
    $('report').hidden = false;
    $('report').scrollIntoView({ block: 'nearest' });
  };
});

// Konfirmasi tulis

let pending = null;

const confirmWord = (d) => d.model || d.path;

async function askToWrite() {
  if (busy) return;
  clearOutcome();
  clearErrors();
  // Kunci sebentar supaya dialog tidak dibuka dua kali.
  $('write-usb').disabled = true;
  try {
    const fields = await api().Validate(readForm());
    if (!$('ISO').value) fields.unshift({ field: 'ISO', message: 'Pilih file ISO Ubuntu Server dulu.' });
    await loadDevices(); // isi dan label terbaru
    const device = selectedDevice();
    if (!device) fields.push({ field: 'Device', message: 'Pilih USB tujuan dulu.' });
    $('write-usb').disabled = false;
    if (fields.length) showFieldErrors(fields);
    else openConfirm(device);
  } catch (err) {
    $('write-usb').disabled = false;
    showOutcome(false, 'USB tidak diubah.', unexpected(err));
  }
}

function openConfirm(d) {
  pending = d;
  $('confirm-model').textContent = d.model || 'Tidak dilaporkan';
  $('confirm-path').textContent = d.path;
  $('confirm-size').textContent = formatSize(d.size);
  $('confirm-labels').textContent = d.labels.join(', ') || 'Tidak ada';
  const contents = d.contents.length ? d.contents
    : ['Tidak terlihat (tidak ada partisi yang ter-mount). Bukan berarti USB kosong.'];
  $('confirm-contents').replaceChildren(...contents.map((name) => element('li', name)));
  $('confirm-word').textContent = confirmWord(d);
  $('confirm-input').value = '';
  $('confirm-ok').disabled = true;
  $('confirm').showModal();
  $('confirm-input').focus();
}

function closeConfirm() {
  pending = null;
  $('confirm').close();
  $('write-usb').focus();
}

function submitConfirm(event) {
  event.preventDefault();
  const typed = $('confirm-input').value;
  if (!pending || typed !== confirmWord(pending)) return;
  const device = pending;
  closeConfirm();
  writeUSB(device, typed);
}

// Profil

async function saveProfile() {
  clearOutcome();
  try {
    const r = await api().SaveProfile(readForm());
    if (r.ok) showOutcome(true, 'Profil disimpan tanpa password.', r.path);
    else if (!r.cancelled) showOutcome(false, 'Profil tidak disimpan.', sentence(r.error));
  } catch (err) {
    showOutcome(false, 'Profil tidak disimpan.', unexpected(err));
  }
}

async function loadProfile() {
  clearOutcome();
  try {
    const r = await api().LoadProfile();
    if (r.ok) {
      clearErrors();
      fillForm(r.config);
      showOutcome(true, 'Profil dimuat.', 'Password tidak ada di profil, isi sendiri.');
    } else if (!r.cancelled) {
      showOutcome(false, 'Profil tidak dimuat, isian tidak berubah.', sentence(r.error));
    }
  } catch (err) {
    showOutcome(false, 'Profil tidak dimuat, isian tidak berubah.', unexpected(err));
  }
}

// Awal

function fillTimezones() {
  const zones = typeof Intl.supportedValuesOf === 'function'
    ? Intl.supportedValuesOf('timeZone')
    : ['Asia/Jakarta', 'Asia/Makassar', 'Asia/Jayapura', 'Asia/Pontianak'];
  $('timezones').replaceChildren(...['UTC', ...zones].map((z) => {
    const option = document.createElement('option');
    option.value = z;
    return option;
  }));
}

async function init() {
  $('pick-iso').addEventListener('click', () =>
    pickInto('PickISO', 'ISO', (path) => { $('ISO').value = path; }));
  $('pick-key').addEventListener('click', () => pickInto('PickSSHKey', 'SSHKeyPath', selectKey));
  $('verify-iso').addEventListener('click', verifyISO);
  $('reload-devices').addEventListener('click', loadDevices);
  $('Device').addEventListener('change', () => { setError('Device', ''); describeDevice(); });
  $('toggle-password').addEventListener('click', () => {
    const show = $('Password').type === 'password';
    $('Password').type = show ? 'text' : 'password';
    $('toggle-password').textContent = show ? 'Sembunyikan' : 'Tampilkan';
  });
  for (const id of errorFields) $(id).addEventListener('input', () => setError(id, ''));
  $('SSHPassword').addEventListener('change', () => setError('SSHKeyPath', ''));
  for (const id of sizeFields) $(id).addEventListener('input', updateMinSSD);
  $('save-profile').addEventListener('click', saveProfile);
  $('load-profile').addEventListener('click', loadProfile);
  $('read-report').addEventListener('click', readReport);
  $('save-iso').addEventListener('click', saveISO);
  $('write-usb').addEventListener('click', askToWrite);
  $('cancel').addEventListener('click', cancelJob);
  $('confirm-input').addEventListener('input', () => {
    $('confirm-ok').disabled = !pending || $('confirm-input').value !== confirmWord(pending);
  });
  $('confirm-form').addEventListener('submit', submitConfirm);
  $('confirm-cancel').addEventListener('click', closeConfirm);
  $('confirm').addEventListener('cancel', (event) => { event.preventDefault(); closeConfirm(); });

  window.runtime.EventsOn('progress', showProgress);
  window.runtime.EventsOn('closing', () => {
    cancelling = true;
    $('cancel').disabled = true;
    $('progress-text').textContent = 'Menutup setelah pekerjaan berhenti…';
    announce('Menutup setelah pekerjaan berhenti');
  });

  fillTimezones();
  try {
    const [config, keys] = await Promise.all([api().Defaults(), api().ListSSHKeys()]);
    const none = element('option', 'Tanpa kunci');
    none.value = '';
    $('SSHKeyPath').replaceChildren(none);
    keys.forEach(addKey);
    fillForm(config);
    selectKey(keys[0] || '');
    await loadDevices();
  } catch (err) {
    showOutcome(false, 'Aplikasi gagal memuat isian awal.', unexpected(err));
  }
}

init();
