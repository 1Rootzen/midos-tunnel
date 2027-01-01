<script setup>
import { computed } from 'vue';
import { NODE_STATE, nodeName } from '../lib/fleet.js';
import FormField from './FormField.vue';

// One end of a combined tunnel: a server the panel already manages, or the
// login of a new one. It edits the object it is given in place.
const props = defineProps({
  e: { type: Object, required: true }, // { id, ip, label, ssh_user, ssh_port, password, key }; id 'new' asks for a login
  role: { type: String, required: true }, // iran or kharej
  fleet: { type: Object, required: true },
  other: { type: String, default: '' }, // the server chosen for the other end
  disabled: { type: Boolean, default: false },
});

const linked = (id) => props.other && props.fleet.links.some((l) => (l.a === id && l.b === props.other) || (l.b === id && l.a === props.other));
const choices = computed(() => {
  const { nodes, links } = props.fleet;
  const role = props.fleet.self_role || 'none';
  const busy = links.some((l) => l.a === 'self' || l.b === 'self');
  return nodes.filter((n) => (n.kind === 'self' ? role === props.role || (!busy && props.other !== 'self') : n.kind === props.role && n.state));
});
</script>

<template>
  <div class="combo-end">
    <FormField :label="$t(role === 'iran' ? 'سرور ایران' : 'سرور خارج')">
      <select v-model="e.id" :disabled="disabled">
        <option v-for="n in choices" :key="n.id" :value="n.id" :disabled="n.kind !== 'self' && n.state !== 'ready' || linked(n.id)">
          {{ n.kind === 'self' ? $t('همین سرور ({name})', { name: n.host || nodeName(n) }) : nodeName(n) + (n.ip ? ' · ' + n.ip : '') }}{{
            linked(n.id) ? ' — ' + $t('از قبل تانل دارد') : (n.kind !== 'self' && n.state !== 'ready' ? ' — ' + $t((NODE_STATE[n.state] || [])[1]) : '') }}
        </option>
        <option value="new">{{ $t('سرور تازه (با IP و رمز SSH)') }}</option>
      </select>
    </FormField>
    <template v-if="e.id === 'new'">
      <div class="row">
        <FormField :label="$t('IP سرور')"><input v-model="e.ip" type="text" dir="ltr" placeholder="203.0.113.10" autocomplete="off" :disabled="disabled" /></FormField>
        <FormField :label="$t('رمز SSH')"><input v-model="e.password" type="password" dir="ltr" autocomplete="new-password" :disabled="disabled" /></FormField>
      </div>
      <details class="adv"><summary>{{ $t('نام، کاربر، پورت و کلید SSH') }}</summary>
        <FormField :label="$t('نام سرور')"><input v-model="e.label" type="text" maxlength="40" :placeholder="$t('مثلاً de-hetzner')" :disabled="disabled" /></FormField>
        <div class="row">
          <FormField :label="$t('کاربر SSH')"><input v-model="e.ssh_user" type="text" dir="ltr" :disabled="disabled" /></FormField>
          <FormField :label="$t('پورت SSH')"><input v-model.number="e.ssh_port" type="number" dir="ltr" min="1" max="65535" :disabled="disabled" /></FormField>
        </div>
        <FormField :label="$t('کلید خصوصی SSH')"><textarea v-model="e.key" dir="ltr" placeholder="-----BEGIN OPENSSH PRIVATE KEY-----" :disabled="disabled"></textarea></FormField>
      </details>
    </template>
  </div>
</template>
