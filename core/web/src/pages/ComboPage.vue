<script setup>
import { ref, reactive, shallowRef, computed } from 'vue';
import { api } from '../lib/api.js';
import { usePoll } from '../lib/poll.js';
import { fail, toast } from '../lib/toast.js';
import { confirmBox } from '../lib/confirm.js';
import { t, fwd } from '../lib/i18n.js';
import { ms, split } from '../lib/format.js';
import { COMBO, comboName } from '../lib/combo.js';
import { nodeName, roleOf, cableState, cableRtt, portPairs, STATE_TEXT, STEP_ICON } from '../lib/fleet.js';
import PageHead from '../components/PageHead.vue';
import FormField from '../components/FormField.vue';
import ComboEnd from '../components/ComboEnd.vue';
import CableEditWindow from '../components/CableEditWindow.vue';
import AppIcon from '../components/AppIcon.vue';

// Combined tunnels: pick a type and two servers, and the panel chooses every
// setting, builds the tunnel on both and tests it with real data. The build
// runs on the panel, so leaving the page does not stop it.
const fleet = shallowRef(null);
const job = shallowRef(null);
const editing = ref('');
const removing = ref('');
const sending = ref(false);
const shown = ref(false); // the job panel: a running build, or one started here

const end = () => ({ id: 'new', label: '', ip: '', ssh_user: 'root', ssh_port: 22, password: '', key: '' });
const f = reactive({ type: 'tls', iran: end(), kharej: end(), ports: '', udp_ports: '' });
let seeded = false;
let wasRunning = false;

const byId = computed(() => Object.fromEntries(((fleet.value && fleet.value.nodes) || []).map((n) => [n.id, n])));
const running = computed(() => !!job.value && !job.value.done);

const { refresh } = usePoll(async () => {
  const [fl, j] = await Promise.all([api('GET', '/api/fleet'), api('GET', '/api/combo')]);
  fleet.value = fl;
  job.value = j.job;
  if (running.value) shown.value = true;
  if (!seeded) { seeded = true; seed(); }
  if (wasRunning && !running.value) finished();
  wasRunning = running.value;
}, 2000);

// start on the servers the panel already has, as far as the choice is clear
function seed() {
  const ready = (role) => fleet.value.nodes.filter((n) => roleOf(n, fleet.value.self_role) === role && (n.kind === 'self' || n.state === 'ready'));
  const ir = ready('iran')[0];
  if (ir) f.iran.id = ir.id;
  const free = ready('kharej').find((n) => !fleet.value.links.some((l) => (l.a === n.id && l.b === f.iran.id) || (l.b === n.id && l.a === f.iran.id)));
  if (free && free.id !== f.iran.id) f.kharej.id = free.id;
}

// new servers stay in the fleet whatever came of the tunnel: the next try
// picks them from the list, without their password
function finished() {
  for (const role of ['iran', 'kharej']) {
    const n = byId.value[job.value[role]];
    if (n && (n.kind === 'self' || n.state === 'ready')) Object.assign(f[role], { id: n.id, password: '', key: '' });
  }
  // this pair is done: the form is ready for another server abroad
  if (job.value.ok) { f.ports = ''; f.udp_ports = ''; Object.assign(f.kharej, end()); }
  toast(t(job.value.ok ? 'تانل ساخته شد و داده از آن رد می‌شود' : 'تانل ساخته نشد؛ دلیلش در مرحله‌ها نوشته شده'), job.value.ok ? 'ok' : 'err');
}

function check() {
  for (const [role, name] of [['iran', 'ایران'], ['kharej', 'خارج']]) {
    if (f[role].id !== 'new') continue;
    if (!f[role].ip.trim()) return t('IP سرور {role} را وارد کنید', { role: t(name) });
    if (!f[role].password && !f[role].key.trim()) return t('رمز یا کلید SSH سرور {role} را وارد کنید', { role: t(name) });
  }
  if (!split(f.ports).length && !split(f.udp_ports).length) return t('حداقل یک پورت وارد کنید');
  return '';
}

async function build() {
  const why = check();
  if (why) { toast(why, 'err'); return; }
  const side = (e) => (e.id !== 'new' ? { id: e.id } : { label: e.label.trim(), ip: e.ip.trim(), ssh_user: e.ssh_user.trim(), ssh_port: Number(e.ssh_port) || 22, password: e.password, key: e.key });
  sending.value = true;
  try {
    await api('POST', '/api/combo', { type: f.type, iran: side(f.iran), kharej: side(f.kharej), ports: f.ports, udp_ports: f.udp_ports });
    shown.value = true;
    wasRunning = true;
    await refresh();
  } catch (e) { fail(e); }
  sending.value = false;
}

const rows = computed(() => ((fleet.value && fleet.value.links) || []).filter((l) => l.combo && !(running.value && l.id === job.value.link)).map((l) => {
  const [a, b] = [byId.value[l.a] || {}, byId.value[l.b] || {}];
  const [ir, kh] = a.role === 'kharej' ? [b, a] : [a, b];
  return { id: l.id, type: l.combo, ends: nodeName(ir) + ' ' + fwd() + ' ' + nodeName(kh), st: cableState(l, byId.value), rtt: cableRtt(l, byId.value),
    ports: portPairs(l.ports), udp: portPairs(l.udp_ports) };
}));
const DOT = { up: 'ok', warn: 'warn', down: 'bad', missing: 'bad' };
const portText = (p) => (p.iran === p.remote ? p.iran : p.iran + '→' + p.remote);

async function remove(r) {
  if (!(await confirmBox(t('حذف تانل {ends}', { ends: r.ends }), t('تانل از روی هر دو سرور برداشته می‌شود و کاربرانش قطع می‌شوند. خود سرورها می‌مانند.'), t('حذف'), true))) return;
  removing.value = r.id;
  try {
    await api('POST', '/api/fleet/unlink', { id: r.id });
    toast(t('تانل حذف شد'), 'ok');
  } catch (e) { fail(e); }
  removing.value = '';
  refresh();
}
</script>

<template>
  <div>
    <PageHead :title="$t('تانل ترکیبی')" tag="ONE-CLICK TUNNELS" />
    <p class="muted combo-intro">{{ $t('نوع تانل و دو سرور را انتخاب کنید؛ پورت اتصال، سرعت و بقیهٔ تنظیمات را پنل خودش تعیین می‌کند، تانل را روی هر دو سرور می‌سازد و با دادهٔ واقعی آزمایش می‌کند. اگر کار نکند همه‌چیز را برمی‌گرداند.') }}</p>

    <div v-if="!fleet" class="boot"><div class="boot-mark"></div></div>
    <template v-else>
      <div class="combo-types" role="radiogroup" :aria-label="$t('نوع تانل')">
        <button v-for="(c, k) in COMBO" :key="k" type="button" role="radio" class="card combo-type" :class="{ on: f.type === k }" :aria-checked="f.type === k" :disabled="running" @click="f.type = k">
          <span class="combo-top"><AppIcon :name="c.icon" /><span class="tag">{{ c.tag }}</span></span>
          <b>{{ $t(c.name) }} <span v-if="c.best" class="pill">{{ $t('پیشنهادی') }}</span></b>
          <small>{{ $t(c.text) }}</small>
        </button>
      </div>

      <form class="card combo-form" @submit.prevent="build">
        <div class="grid-2">
          <ComboEnd :e="f.iran" role="iran" :fleet="fleet" :other="f.kharej.id" :disabled="running" />
          <ComboEnd :e="f.kharej" role="kharej" :fleet="fleet" :other="f.iran.id" :disabled="running" />
        </div>
        <div class="grid-2 combo-ports">
          <FormField :label="$t('پورت‌های TCP کاربران')" :hint="$t('همان پورت‌های کانفیگ‌ها روی سرور خارج. 8443:443 یعنی پورت 8443 ایران به پورت 443 خارج.')"><input v-model="f.ports" type="text" dir="ltr" placeholder="2096, 8443:443" :disabled="running" /></FormField>
          <FormField :label="$t('پورت‌های UDP (اختیاری)')"><input v-model="f.udp_ports" type="text" dir="ltr" placeholder="51820" :disabled="running" /></FormField>
        </div>
        <p v-if="f.iran.id === 'new' || f.kharej.id === 'new'" class="hint">{{ $t('روی سرور تازه فقط خود تانل و پیش‌نیازهایش نصب می‌شود؛ سرویس‌های دیگرش دست نمی‌خورند. رمز SSH ذخیره نمی‌شود.') }}</p>
        <div class="form-actions">
          <button type="submit" class="btn primary" :disabled="running || sending"><span v-if="running || sending" class="spin"></span><AppIcon v-else name="play" /> {{ $t(running ? 'در حال ساخت…' : 'ساخت تانل') }}</button>
        </div>
      </form>

      <div v-if="job && shown" class="card combo-job" aria-live="polite">
        <div class="card-head">
          <h3><AppIcon name="pulse" :class="{ live: running }" /> {{ $t(comboName(job.type)) }}</h3>
          <span class="pill" :class="{ ok: job.done && job.ok, bad: job.done && !job.ok }">{{ $t(!job.done ? 'در حال ساخت…' : job.ok ? 'ساخته شد' : 'ساخته نشد') }}</span>
        </div>
        <ol class="srv-steps">
          <li v-for="(s, i) in job.steps" :key="i" :class="s.state">
            <span class="ic"><span v-if="s.state === 'run'" class="spin"></span><template v-else>{{ STEP_ICON[s.state] }}</template></span>
            <div><b>{{ $t(s.name) }}</b><small v-if="s.note">{{ $t(s.note) }}</small></div>
          </li>
        </ol>
        <details v-if="job.tail" class="adv" :open="job.done && !job.ok"><summary>{{ $t('خروجی کامل') }}</summary><pre class="code srv-log">{{ job.tail }}</pre></details>
      </div>

      <template v-if="rows.length">
        <div class="section-title">{{ $t('تانل‌های ترکیبی ساخته‌شده') }}</div>
        <div class="tunnels">
          <div v-for="r in rows" :key="r.id" class="card trow combo-row">
            <div class="tname"><i class="dot" :class="DOT[r.st] || ''"></i><span>{{ r.ends }}</span></div>
            <div class="tcell"><div class="tag">TYPE</div><div class="v">{{ $t(comboName(r.type)) }}</div></div>
            <div class="tcell"><div class="tag">PORTS</div><div class="tports" dir="ltr" :title="$t('پورت روی ایران → پورت روی سرور خارج')">
              <span v-for="(p, k) in r.ports" :key="'t' + k">{{ portText(p) }}</span><span v-for="(p, k) in r.udp" :key="'u' + k">UDP {{ portText(p) }}</span></div></div>
            <div class="tcell"><div class="tag">RTT</div><div class="v"><span v-if="r.rtt" class="num">{{ ms(r.rtt) }}</span><span v-else class="faint">—</span></div></div>
            <div class="tcell"><div class="tag">STATUS</div><div class="v">{{ $t(STATE_TEXT[r.st] || r.st) }}</div></div>
            <span class="trow-end">
              <button type="button" class="btn small icon-only" :title="$t('تغییر پورت‌ها')" :disabled="running || !!removing" @click="editing = r.id"><AppIcon name="edit" /></button>
              <button type="button" class="btn small danger icon-only" :title="$t('حذف')" :disabled="running || !!removing" @click="remove(r)"><span v-if="removing === r.id" class="spin"></span><AppIcon v-else name="trash" /></button>
            </span>
          </div>
        </div>
      </template>
    </template>
    <CableEditWindow v-if="editing" :id="editing" @close="editing = ''" @saved="refresh()" />
  </div>
</template>

<style>
.combo-intro { max-width: 78ch; line-height: 1.9; margin: 0 0 16px; }
.combo-types { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 12px; }
.combo-type { display: flex; flex-direction: column; gap: 8px; margin: 0 !important; font: inherit; color: var(--ti-2); text-align: start; cursor: pointer; transition: border-color 0.2s, background 0.2s; }
.combo-type:disabled { cursor: default; opacity: 0.6; }
.combo-type b { color: var(--ti); font-size: 15px; }
.combo-type small { color: var(--ti-3); font-size: 12.5px; line-height: 1.8; }
.combo-type .ic { font-size: 22px; color: var(--ti-3); }
.combo-type.on { border-color: var(--accent-2); background: var(--accent-soft); }
.combo-type.on .ic, .combo-type.on .pill { color: var(--accent-2); }
.combo-type.on small { color: var(--ti-2); }
.combo-type:focus-visible { outline: 2px solid var(--accent-2); outline-offset: 2px; }
.combo-top { display: flex; align-items: center; justify-content: space-between; }
.combo-form { margin-top: 16px; }
.combo-form .field { margin-bottom: 10px; }
.combo-form .combo-ports { margin-top: 6px; }
.combo-form .form-actions { margin-top: 12px; }
.combo-job .srv-steps { margin-top: 4px; }
.combo-job .pill.ok { color: var(--ok); }
.combo-job .pill.bad { color: var(--bad); }
@media (max-width: 1100px) { .combo-types { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
@media (max-width: 560px) { .combo-types { grid-template-columns: 1fr; } }
</style>
