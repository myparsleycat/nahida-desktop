<script setup lang="ts">
import { useData, withBase } from "vitepress";
import { computed } from "vue";

const props = defineProps<{ name: string; alt: string }>();
const { lang } = useData();
const src = computed(() => withBase(`/screenshots/${lang.value}/${props.name}.png`));
</script>

<template>
    <a :href="src" target="_blank" rel="noopener" class="screenshot">
        <img :src="src" :alt="alt" width="1680" height="1050" loading="lazy" />
    </a>
</template>

<style scoped>
.screenshot {
    display: block;
    margin: 1rem 0;
    cursor: zoom-in;
}

img {
    width: 100%;
    height: auto;
    border-radius: 8px;
}
</style>
