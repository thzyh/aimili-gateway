<script setup lang="ts">
import { computed } from 'vue'

const props = withDefaults(
  defineProps<{
    code?: string | null
    size?: 'sm' | 'md'
  }>(),
  {
    code: '',
    size: 'sm',
  },
)

const norm = computed(() => {
  const c = (props.code ?? '').trim().toUpperCase()
  return c === 'UK' ? 'GB' : c
})

const sizeClass = computed(() =>
  props.size === 'md' ? 'h-4 w-6 rounded-[3px]' : 'h-3.5 w-5 rounded-[2px]',
)
</script>

<template>
  <span
    class="inline-flex shrink-0 items-center justify-center overflow-hidden border border-white/15 bg-[#0A162D] align-middle shadow-xs"
    :class="sizeClass"
    :title="norm || '未知地区'"
    aria-hidden="true"
  >
    <!-- JP 日本 -->
    <svg v-if="norm === 'JP'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="16" fill="#FFFFFF" />
      <circle cx="12" cy="8" r="4.5" fill="#BC002D" />
    </svg>

    <!-- KR 韩国 -->
    <svg v-else-if="norm === 'KR'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="16" fill="#FFFFFF" />
      <circle cx="12" cy="8" r="4" fill="#CD2E3A" />
      <path d="M8,8 A4,4 0 0,0 16,8 A2,2 0 0,0 12,8 A2,2 0 0,1 8,8 Z" fill="#0047A0" />
      <g stroke="#111827" stroke-width="1">
        <line x1="3.5" y1="3.5" x2="6.5" y2="5.5" />
        <line x1="17.5" y1="5.5" x2="20.5" y2="3.5" />
        <line x1="3.5" y1="12.5" x2="6.5" y2="10.5" />
        <line x1="17.5" y1="10.5" x2="20.5" y2="12.5" />
      </g>
    </svg>

    <!-- US 美国 -->
    <svg v-else-if="norm === 'US'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="16" fill="#FFFFFF" />
      <g fill="#B22234">
        <rect y="0" width="24" height="2" />
        <rect y="4" width="24" height="2" />
        <rect y="8" width="24" height="2" />
        <rect y="12" width="24" height="2" />
      </g>
      <rect width="10.5" height="9" fill="#3C3B6E" />
      <g fill="#FFFFFF">
        <circle cx="2.5" cy="2.3" r="0.6" />
        <circle cx="5.2" cy="2.3" r="0.6" />
        <circle cx="8" cy="2.3" r="0.6" />
        <circle cx="3.8" cy="4.5" r="0.6" />
        <circle cx="6.6" cy="4.5" r="0.6" />
        <circle cx="2.5" cy="6.7" r="0.6" />
        <circle cx="5.2" cy="6.7" r="0.6" />
        <circle cx="8" cy="6.7" r="0.6" />
      </g>
    </svg>

    <!-- VN 越南 -->
    <svg v-else-if="norm === 'VN'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="16" fill="#DA251D" />
      <polygon points="12,3.2 13.3,7.1 17.4,7.1 14.1,9.5 15.3,13.4 12,11 8.7,13.4 9.9,9.5 6.6,7.1 10.7,7.1" fill="#FFFF00" />
    </svg>

    <!-- TH 泰国 -->
    <svg v-else-if="norm === 'TH'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="16" fill="#A51931" />
      <rect y="2.6" width="24" height="10.8" fill="#F4F5F8" />
      <rect y="5.2" width="24" height="5.6" fill="#2D2A4A" />
    </svg>

    <!-- SG 新加坡 -->
    <svg v-else-if="norm === 'SG'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="8" fill="#EF3340" />
      <rect y="8" width="24" height="8" fill="#FFFFFF" />
      <circle cx="6.2" cy="4" r="2.4" fill="#FFFFFF" />
      <circle cx="7.1" cy="4" r="2.1" fill="#EF3340" />
      <circle cx="9.2" cy="3.1" r="0.55" fill="#FFFFFF" />
      <circle cx="10.4" cy="4.2" r="0.55" fill="#FFFFFF" />
      <circle cx="8.9" cy="5.1" r="0.55" fill="#FFFFFF" />
    </svg>

    <!-- HK 香港 -->
    <svg v-else-if="norm === 'HK'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="16" fill="#DE2910" />
      <g fill="#FFFFFF" transform="translate(12,8)">
        <circle cy="-3.2" r="1.4" />
        <circle cx="3" cy="-1" r="1.4" />
        <circle cx="1.9" cy="2.6" r="1.4" />
        <circle cx="-1.9" cy="2.6" r="1.4" />
        <circle cx="-3" cy="-1" r="1.4" />
      </g>
    </svg>

    <!-- TW 台湾 -->
    <svg v-else-if="norm === 'TW'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="16" fill="#FE0000" />
      <rect width="12" height="8" fill="#000095" />
      <circle cx="6" cy="4" r="2.1" fill="#FFFFFF" />
    </svg>

    <!-- GB 英国 -->
    <svg v-else-if="norm === 'GB'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="16" fill="#012169" />
      <path d="M0,0 L24,16 M24,0 L0,16" stroke="#FFFFFF" stroke-width="3" />
      <path d="M0,0 L24,16 M24,0 L0,16" stroke="#C8102E" stroke-width="1.3" />
      <path d="M12,0 V16 M0,8 H24" stroke="#FFFFFF" stroke-width="4.4" />
      <path d="M12,0 V16 M0,8 H24" stroke="#C8102E" stroke-width="2.4" />
    </svg>

    <!-- DE 德国 -->
    <svg v-else-if="norm === 'DE'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="5.34" fill="#111111" />
      <rect y="5.33" width="24" height="5.34" fill="#DD0000" />
      <rect y="10.66" width="24" height="5.34" fill="#FFCE00" />
    </svg>

    <!-- FR 法国 -->
    <svg v-else-if="norm === 'FR'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="8" height="16" fill="#0055A4" />
      <rect x="8" width="8" height="16" fill="#FFFFFF" />
      <rect x="16" width="8" height="16" fill="#EF4135" />
    </svg>

    <!-- NL 荷兰 -->
    <svg v-else-if="norm === 'NL'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="5.34" fill="#AE1C28" />
      <rect y="5.33" width="24" height="5.34" fill="#FFFFFF" />
      <rect y="10.66" width="24" height="5.34" fill="#21468B" />
    </svg>

    <!-- CA 加拿大 -->
    <svg v-else-if="norm === 'CA'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="6" height="16" fill="#FF0000" />
      <rect x="6" width="12" height="16" fill="#FFFFFF" />
      <rect x="18" width="6" height="16" fill="#FF0000" />
      <polygon points="12,3.5 13.4,7 16,6.5 14.3,9 15.2,10.5 12.6,10.2 12.6,12.5 11.4,12.5 11.4,10.2 8.8,10.5 9.7,9 8,6.5 10.6,7" fill="#FF0000" />
    </svg>

    <!-- AU 澳大利亚 -->
    <svg v-else-if="norm === 'AU'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="16" fill="#00008B" />
      <rect width="11" height="7" fill="#012169" />
      <path d="M0,0 L11,7 M11,0 L0,7" stroke="#FFFFFF" stroke-width="1.4" />
      <path d="M5.5,0 V7 M0,3.5 H11" stroke="#FFFFFF" stroke-width="2.2" />
      <path d="M5.5,0 V7 M0,3.5 H11" stroke="#C8102E" stroke-width="1.1" />
      <circle cx="18" cy="4.5" r="0.9" fill="#FFFFFF" />
      <circle cx="16.2" cy="8.5" r="0.9" fill="#FFFFFF" />
      <circle cx="19.8" cy="8" r="0.9" fill="#FFFFFF" />
      <circle cx="18" cy="12" r="1.1" fill="#FFFFFF" />
      <circle cx="5.5" cy="11.5" r="1.4" fill="#FFFFFF" />
    </svg>

    <!-- ID 印度尼西亚 -->
    <svg v-else-if="norm === 'ID'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="8" fill="#CE1126" />
      <rect y="8" width="24" height="8" fill="#FFFFFF" />
    </svg>

    <!-- MY 马来西亚 -->
    <svg v-else-if="norm === 'MY'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="16" fill="#FFFFFF" />
      <g fill="#CC0001">
        <rect y="0" width="24" height="2" />
        <rect y="4" width="24" height="2" />
        <rect y="8" width="24" height="2" />
        <rect y="12" width="24" height="2" />
      </g>
      <rect width="12" height="9" fill="#010066" />
      <circle cx="5.4" cy="4.5" r="2.4" fill="#FFCC00" />
      <circle cx="6.4" cy="4.5" r="2" fill="#010066" />
      <circle cx="8.6" cy="4.5" r="1.1" fill="#FFCC00" />
    </svg>

    <!-- PH 菲律宾 -->
    <svg v-else-if="norm === 'PH'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="8" fill="#0038A8" />
      <rect y="8" width="24" height="8" fill="#CE1126" />
      <polygon points="0,0 10.5,8 0,16" fill="#FFFFFF" />
      <circle cx="3.8" cy="8" r="1.8" fill="#FCD116" />
    </svg>

    <!-- IN 印度 -->
    <svg v-else-if="norm === 'IN'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="5.34" fill="#FF9933" />
      <rect y="5.33" width="24" height="5.34" fill="#FFFFFF" />
      <rect y="10.66" width="24" height="5.34" fill="#138808" />
      <circle cx="12" cy="8" r="1.9" fill="none" stroke="#000080" stroke-width="0.9" />
    </svg>

    <!-- BR 巴西 -->
    <svg v-else-if="norm === 'BR'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="16" fill="#009C3B" />
      <polygon points="12,2.2 21,8 12,13.8 3,8" fill="#FFDF00" />
      <circle cx="12" cy="8" r="3" fill="#002776" />
    </svg>

    <!-- RU 俄罗斯 -->
    <svg v-else-if="norm === 'RU'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="5.34" fill="#FFFFFF" />
      <rect y="5.33" width="24" height="5.34" fill="#0039A6" />
      <rect y="10.66" width="24" height="5.34" fill="#D52B1E" />
    </svg>

    <!-- UA 乌克兰 -->
    <svg v-else-if="norm === 'UA'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="8" fill="#005BBB" />
      <rect y="8" width="24" height="8" fill="#FFD500" />
    </svg>

    <!-- PL 波兰 -->
    <svg v-else-if="norm === 'PL'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="8" fill="#FFFFFF" />
      <rect y="8" width="24" height="8" fill="#DC143C" />
    </svg>

    <!-- SE 瑞典 -->
    <svg v-else-if="norm === 'SE'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="16" fill="#006AA7" />
      <rect x="7" width="3" height="16" fill="#FECC00" />
      <rect y="6.5" width="24" height="3" fill="#FECC00" />
    </svg>

    <!-- CH 瑞士 -->
    <svg v-else-if="norm === 'CH'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="16" fill="#D52B1E" />
      <rect x="10.5" y="3.5" width="3" height="9" fill="#FFFFFF" />
      <rect x="7.5" y="6.5" width="9" height="3" fill="#FFFFFF" />
    </svg>

    <!-- IT 意大利 -->
    <svg v-else-if="norm === 'IT'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="8" height="16" fill="#009246" />
      <rect x="8" width="8" height="16" fill="#FFFFFF" />
      <rect x="16" width="8" height="16" fill="#CE2B37" />
    </svg>

    <!-- ES 西班牙 -->
    <svg v-else-if="norm === 'ES'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="4" fill="#AA151B" />
      <rect y="4" width="24" height="8" fill="#F1BF00" />
      <rect y="12" width="24" height="4" fill="#AA151B" />
    </svg>

    <!-- TR 土耳其 -->
    <svg v-else-if="norm === 'TR'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="16" fill="#E30A17" />
      <circle cx="9.5" cy="8" r="3.6" fill="#FFFFFF" />
      <circle cx="10.8" cy="8" r="2.9" fill="#E30A17" />
      <circle cx="14.5" cy="8" r="1.2" fill="#FFFFFF" />
    </svg>

    <!-- CN 中国 -->
    <svg v-else-if="norm === 'CN'" viewBox="0 0 24 16" class="h-full w-full">
      <rect width="24" height="16" fill="#DE2910" />
      <polygon points="5,2.4 5.7,4.5 7.9,4.5 6.1,5.8 6.8,7.9 5,6.6 3.2,7.9 3.9,5.8 2.1,4.5 4.3,4.5" fill="#FFDE00" />
    </svg>

    <!-- 通用兜底（精美双字母霓虹国别徽章） -->
    <span
      v-else
      class="flex h-full w-full items-center justify-center bg-gradient-to-br from-[#0F2447] to-[#08152C] text-[8px] font-bold tracking-tight text-[#00F0FF]"
    >
      {{ norm.slice(0, 2) || 'GL' }}
    </span>
  </span>
</template>
