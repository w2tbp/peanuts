<script setup lang="ts">
import { computed } from 'vue'
import {
  NConfigProvider,
  NDialogProvider,
  NGlobalStyle,
  NMessageProvider,
  darkTheme,
  dateZhCN,
  zhCN,
  type GlobalThemeOverrides,
} from 'naive-ui'
import { useThemeStore } from './stores/theme'

const themeStore = useThemeStore()

const darkOverrides: GlobalThemeOverrides = {
  common: {
    primaryColor: '#d97757',
    primaryColorHover: '#e58a6c',
    primaryColorPressed: '#c46a4c',
    primaryColorSuppl: '#d97757',
    borderRadius: '8px',
    borderRadiusSmall: '6px',
    bodyColor: '#1b1916',
    cardColor: '#24211c',
    modalColor: '#24211c',
    popoverColor: '#2a2620',
    borderColor: '#3a352c',
    dividerColor: '#332e26',
    textColorBase: '#ece6db',
    textColor1: '#f4efe6',
    textColor2: '#d8d1c4',
    textColor3: '#a79f90',
    placeholderColor: '#8a8275',
    hoverColor: '#2d2822',
    inputColor: '#1f1c18',
    inputColorDisabled: '#1a1815',
    codeColor: '#2a2620',
    tableColor: '#24211c',
    tableHeaderColor: '#2a2620',
  },
}

const lightOverrides: GlobalThemeOverrides = {
  common: {
    primaryColor: '#c2603f',
    primaryColorHover: '#d37352',
    primaryColorPressed: '#a9502f',
    primaryColorSuppl: '#c2603f',
    borderRadius: '8px',
    borderRadiusSmall: '6px',
    bodyColor: '#f3eee4',
    cardColor: '#fbf8f1',
    modalColor: '#fbf8f1',
    popoverColor: '#fffdf8',
    borderColor: '#ddd4c3',
    dividerColor: '#e6decf',
    textColorBase: '#2f2a23',
    textColor1: '#26221c',
    textColor2: '#403a31',
    textColor3: '#7c7365',
    placeholderColor: '#9c9384',
    hoverColor: '#efe8db',
    inputColor: '#f7f3ea',
    codeColor: '#efe8db',
    tableColor: '#fbf8f1',
    tableHeaderColor: '#f1ebdf',
  },
}

const overrides = computed(() => (themeStore.isDark ? darkOverrides : lightOverrides))
</script>

<template>
  <n-config-provider
    :theme="themeStore.isDark ? darkTheme : null"
    :theme-overrides="overrides"
    :locale="zhCN"
    :date-locale="dateZhCN"
  >
    <n-global-style />
    <n-message-provider>
      <n-dialog-provider>
        <router-view />
      </n-dialog-provider>
    </n-message-provider>
  </n-config-provider>
</template>
