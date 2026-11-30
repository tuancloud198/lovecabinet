<script setup>
// "Ngày này năm xưa": memories from this same date 1 week ago, 1 month ago and 1, 2, 3… years ago.
// The backend works out the dates (skipping ones that don't exist, like 31/02). Hidden when nothing matches.
import { ref, computed } from 'vue'
import { Play } from 'lucide-vue-next'
import { displayDate } from '@/format.js'
import { coverPhoto, thumbOf } from '@/photos.js'
import { state, navigate } from '@/store.js'
import PrivatePhoto from '@/components/PrivatePhoto.vue'
import ReplayPlayer from '@/components/ReplayPlayer.vue'
import EmojiIcon from '@/components/EmojiIcon.vue'

// The groups come with the app's data (bootstrap works out the dates and finds their memories).
const LABELS = { week: () => '1 tuần trước', month: () => '1 tháng trước', year: n => `${n} năm trước` }
const groups = computed(() => state.onThisDay.map(g => ({ ...g, label: LABELS[g.kind](g.years) })))
const all = computed(() => groups.value.flatMap(g => g.memories))
const replaying = ref(false)
</script>

<template>
  <section v-if="groups.length" class="on-this-day" aria-label="Ngày này năm xưa">
    <header class="on-this-day-head">
      <h2>Ngày này năm xưa <span class="heart">♡</span></h2>
      <button class="chip" @click="replaying = true"><Play :size="12" fill="currentColor" /> Xem lại</button>
    </header>
    <div v-for="g in groups" :key="g.date" class="on-this-day-group">
      <p class="on-this-day-label"><strong>{{ g.label }}</strong> · {{ displayDate(g.date) }}</p>
      <div class="on-this-day-strip">
        <button v-for="memory in g.memories" :key="memory.id" class="on-this-day-item" @click="navigate('memory', { id: memory.id })">
          <span class="on-this-day-thumb">
            <PrivatePhoto v-if="coverPhoto(memory)" :url="thumbOf(coverPhoto(memory))" alt="" />
            <span v-else><EmojiIcon :emoji="memory.emoji" /></span>
          </span>
          <span class="on-this-day-title">{{ memory.title }}</span>
        </button>
      </div>
    </div>
    <ReplayPlayer v-if="replaying" :memories="all" title="Ngày này năm xưa" @close="replaying = false" />
  </section>
</template>
