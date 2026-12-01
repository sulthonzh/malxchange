<template>
  <div>
    <el-button size="small" :loading="sending" :disabled="cooldown > 0" @click="send">
      {{ cooldown > 0 ? `Resend in ${cooldown}s` : 'Send code' }}
    </el-button>
  </div>
</template>

<script setup lang="ts">
// One shared code-request button (spec #24 code flows all share the
// cooldown mechanic server-side): posts the body the flow needs to the
// code endpoint, then counts down locally so Members do not hammer
// resend. The parent form owns the actual code field.
const props = defineProps<{
  action: string
  codeBody?: Record<string, string>
}>()

const emit = defineEmits<{
  (event: 'sent'): void
  // 'failed' carries the server's named error (audit issue #116): the
  // parent renders it in the form's error slot. It is a DISTINCT
  // event — the button used to emit 'sent' from its catch block, so
  // every call site announced a code that never went out.
  (event: 'failed', message: string): void
}>()

const { apiFetch } = useApi()

const sending = ref(false)
const cooldown = ref(0)
let timer: ReturnType<typeof setInterval> | undefined

onUnmounted(() => {
  if (timer !== undefined) {
    clearInterval(timer)
  }
})

async function send(): Promise<void> {
  sending.value = true
  try {
    await apiFetch(props.action, { method: 'POST', body: props.codeBody ?? {} })
    emit('sent')
    cooldown.value = 30
    timer = setInterval(() => {
      cooldown.value -= 1
      if (cooldown.value <= 0 && timer !== undefined) {
        clearInterval(timer)
        timer = undefined
      }
    }, 1000)
  } catch (error) {
    // No 'sent', no cooldown: nothing went out, so the member can
    // retry at once, and the parent surfaces the server's sentence
    // through 'failed' (audit issue #116).
    emit('failed', error instanceof Error ? error.message : 'The code could not be sent.')
  } finally {
    sending.value = false
  }
}
</script>
