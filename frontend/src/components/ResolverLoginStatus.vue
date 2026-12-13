<script setup lang="ts">
import { ref } from "vue";
import type { ResolverLoginStatus } from "../lib/resolver-credentials";

defineProps<{ name: string; status: ResolverLoginStatus }>();
const expanded = ref(false);
</script>

<template>
  <div class="resolver-heading">
    <h2>{{ name }}<span> · Cookie</span></h2>
    <button v-if="status.account" class="badge ok account" type="button" :class="{ expanded }"
      :title="status.label" :aria-expanded="expanded" @click="expanded = !expanded">
      <span>已登录</span><bdi>{{ status.account }}</bdi>
    </button>
    <span v-else class="badge" :class="status.color" role="status">{{ status.label }}</span>
  </div>
</template>

<style scoped>
.resolver-heading { display: flex; align-items: center; gap: 10px; flex: 1; min-width: 0; }
.resolver-heading h2 { flex: none; white-space: nowrap; }
.account { min-width: 0; border: 0; cursor: pointer; gap: 6px; }
.account bdi { min-width: 0; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.account.expanded bdi { white-space: normal; overflow-wrap: anywhere; max-height: 12dvh; overflow: auto; }
@media (max-width: 420px) {
  .resolver-heading h2 span { display: none; }
  .account { min-height: 32px; }
}
</style>
