<script setup>
import { ref, onMounted } from 'vue'
import { Camera, LogOut, Pencil } from 'lucide-vue-next'
import { daysTogether, nextBirthday } from '@/anniversaries.js'
import { api, upload } from '@/api.js'
import { uploadablePhoto } from '@/photos.js'
import { daysUntil, displayDate } from '@/format.js'
import { state, partner, run, signOut, toast } from '@/store.js'
import AppHeader from '@/components/AppHeader.vue'
import BottomSheet from '@/components/BottomSheet.vue'
import CharacterAvatar from '@/components/CharacterAvatar.vue'
import CoupleDatesSheet from '@/components/CoupleDatesSheet.vue'
import UserTag from '@/components/UserTag.vue'

// Release check: both versions are the image tags, so after a deploy you can see it went live.
const frontendVersion = import.meta.env.VITE_APP_VERSION || 'dev'
const backendVersion = ref('…')
onMounted(() => api('auth/config/').then(data => { backendVersion.value = data.version || 'dev' }).catch(() => { backendVersion.value = '?' }))
const editing = ref(false)
// "06/03/1998 · còn 102 ngày đến sinh nhật 29 tuổi" (or "hôm nay")
function birthdayText(born) {
  const next = nextBirthday(born)
  const days = daysUntil(next.date)
  return `${displayDate(born)} · ${days ? `còn ${days} ngày đến sinh nhật ${next.age} tuổi` : `hôm nay tròn ${next.age} tuổi 🎉`}`
}

// Own profile picture instead of the dog character (cropped to a square by the server).
function applyMe(user) {
  state.me = user
  const member = state.couple?.members.find(m => m.id === user.id)
  if (member) Object.assign(member, user)
}
function changeAvatar(event) {
  const file = event.target.files[0]
  event.target.value = ''
  if (!file) return
  run(async () => {
    const body = new FormData()
    body.append('file', await uploadablePhoto(file))
    applyMe(await upload('users/me/avatar/', body))
    toast('Đã đổi ảnh đại diện!')
  })
}
function resetAvatar() {
  if (!window.confirm('Dùng lại hình chú cún làm ảnh đại diện?')) return
  run(async () => {
    applyMe(await api('users/me/avatar/', { method: 'DELETE' }))
    toast('Đã dùng lại hình chú cún.')
  })
}
const editingDates = ref(false)
const form = ref({})
function startEdit() {
  const { display_name, gender, birth_date, bio } = state.me
  form.value = { display_name, gender, birth_date: birth_date || '', bio }
  state.error = ''
  editing.value = true
}
function save() {
  run(async () => {
    state.me = await api('users/me/', { method: 'PATCH', body: { ...form.value, birth_date: form.value.birth_date || null } })
    const member = state.couple.members.find(m => m.id === state.me.id)
    if (member) Object.assign(member, state.me)
    editing.value = false
    toast('Đã lưu hồ sơ!')
  })
}
</script>

<template>
  <div class="page">
    <AppHeader title="Hồ sơ">
      <button class="icon-button" aria-label="Chỉnh sửa hồ sơ" @click="startEdit"><Pencil :size="20" /></button>
    </AppHeader>
    <section class="profile-card card">
      <label class="avatar-edit" :class="{ busy: state.busy }">
        <CharacterAvatar :user="state.me" mood="happy" :size="112" />
        <span class="avatar-edit-badge" aria-hidden="true"><Camera :size="16" /></span>
        <span class="visually-hidden">Đổi ảnh đại diện</span>
        <input type="file" accept="image/jpeg,image/png,image/webp,image/heic,image/heif,.heic,.heif" :disabled="state.busy" @change="changeAvatar" />
      </label>
      <button v-if="state.me.avatar_url" class="link-button avatar-reset" :disabled="state.busy" @click="resetAvatar">Dùng lại hình chú cún</button>
      <h2>{{ state.me.display_name }}</h2>
      <p class="muted">@{{ state.me.username }}</p>
      <UserTag :tag="state.me.tag" class="big-tag" />
      <div class="chips">
        <span v-if="state.me.gender" class="chip soft">{{ state.me.gender === 'Nam' ? 'Nam ♂' : state.me.gender === 'Nữ' ? 'Nữ ♀' : state.me.gender }}</span>
        <span v-if="state.me.birth_date" class="chip soft">🎂 {{ displayDate(state.me.birth_date) }}</span>
      </div>
      <p class="bio">{{ state.me.bio || 'Chưa có lời giới thiệu.' }}</p>
    </section>
    <section v-if="partner" class="card partner-card">
      <h3>Đã kết nối với <span class="heart">♡</span></h3>
      <div class="partner-row">
        <CharacterAvatar :user="partner" mood="happy" :size="56" />
        <div><strong>{{ partner.display_name }}</strong><small class="muted">{{ partner.tag }}</small></div>
      </div>
      <dl class="partner-info">
        <div v-if="partner.gender"><dt>Giới tính</dt><dd>{{ partner.gender === 'Nam' ? 'Nam ♂' : partner.gender === 'Nữ' ? 'Nữ ♀' : partner.gender }}</dd></div>
        <div><dt>🎂 Sinh nhật</dt><dd>{{ partner.birth_date ? birthdayText(partner.birth_date) : 'Chưa cập nhật' }}</dd></div>
        <div><dt>Giới thiệu</dt><dd :class="{ muted: !partner.bio }">{{ partner.bio || 'Chưa có lời giới thiệu.' }}</dd></div>
      </dl>
      <div class="couple-dates">
        <span>👋 Gặp nhau: <strong>{{ state.couple.met_on ? displayDate(state.couple.met_on) : '—' }}</strong></span>
        <span>💘 Yêu nhau: <strong>{{ state.couple.dating_since ? displayDate(state.couple.dating_since) : '—' }}</strong></span>
        <button class="icon-button" aria-label="Sửa ngày của chúng mình" @click="editingDates = true"><Pencil :size="16" /></button>
      </div>
      <div class="stats">
        <div v-if="daysTogether(state.couple)"><strong>{{ daysTogether(state.couple) }}</strong><small>ngày bên nhau</small></div>
        <div><strong>{{ state.couple.memory_count }}</strong><small>kỷ niệm</small></div>
        <div><strong>{{ state.jars.length }}</strong><small>hũ</small></div>
        <div><strong>{{ state.events.length }}</strong><small>sự kiện</small></div>
      </div>
    </section>
    <button class="btn outline block" :disabled="state.busy" @click="signOut"><LogOut :size="18" /> Đăng xuất</button>
    <p class="app-version">Phiên bản giao diện {{ frontendVersion }} · máy chủ {{ backendVersion }}</p>

    <CoupleDatesSheet v-if="editingDates" @close="editingDates = false" />
    <BottomSheet v-if="editing" title="Hồ sơ của bạn ♡" @close="editing = false">
      <form class="stack" @submit.prevent="save">
        <label class="field">Tên hiển thị<input v-model="form.display_name" required maxlength="100" /></label>
        <fieldset class="field"><legend>Giới tính</legend>
          <div class="segmented">
            <button type="button" :class="{ active: form.gender === 'Nam' }" @click="form.gender = 'Nam'">Nam ♂</button>
            <button type="button" :class="{ active: form.gender === 'Nữ' }" @click="form.gender = 'Nữ'">Nữ ♀</button>
          </div>
        </fieldset>
        <label class="field">Ngày sinh<input v-model="form.birth_date" type="date" /></label>
        <label class="field">Giới thiệu<textarea v-model="form.bio" maxlength="120" rows="3"></textarea><span class="counter">{{ form.bio.length }}/120</span></label>
        <p v-if="state.error" class="form-error" role="alert">{{ state.error }}</p>
        <button class="btn primary block" :disabled="state.busy">Lưu</button>
      </form>
    </BottomSheet>
  </div>
</template>
