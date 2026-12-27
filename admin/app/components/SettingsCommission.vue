<script setup lang="ts">
// 业绩与提成：先是提成方案，再是业绩怎么算、工资什么时候锁。没有门店设置权限的人只看后面几块规则。
const { can } = useMe()
</script>

<template>
  <div class="space-y-11">
    <CommissionScheme v-if="can('settings.manage')" />
    <SettingsHead v-else title="业绩与提成" />
    <SettingBlock class="max-w-180" section="commission" block="performance" title="业绩归属" />
    <SettingsRatios class="max-w-180" />
    <SettingBlock class="max-w-180" section="commission" block="payroll" title="工资" />
  </div>
</template>
