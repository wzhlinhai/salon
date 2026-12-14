<script setup lang="ts">
// 人的头像（DESIGN.md 头像）：名字首字放在浅灰圆里，顾客和员工同一个写法。
// 不按人上色：颜色只留给要人动手的事（DESIGN.md「颜色只留给有事的东西」）；只做装饰，读屏读旁边的名字。
// 全站头像只有这四档，不在页面里另写圆（之前各页手写 24、26、28、30、32、40、56 七种大小、两种灰，同一个人换页就变样）：
// sm 24px 用在窄行（报表排名、首页在岗），默认 32px 用在一行一位的列表（顾客、员工、收银进行中），
// md 44px 用在小卡片头（轮牌椅子、顾客小卡片、AI 查到的顾客），lg 64px 用在档案页和收银小票的抬头。
defineProps<{ name: string, size?: 'sm' | 'md' | 'lg' }>()

const sizeClass = { sm: 'size-6 text-xs', md: 'size-11 text-figure', lg: 'size-16 text-figure' }
</script>

<template>
  <span
    class="grid shrink-0 place-items-center rounded-full bg-tag-gray text-toned"
    :class="size ? sizeClass[size] : 'size-8 text-sm'"
    aria-hidden="true"
  >{{ name.slice(0, 1) }}</span>
</template>
