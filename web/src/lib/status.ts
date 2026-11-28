import { reactive } from 'vue'

/** Page-level status: the request ID of the last failed request, for the footer. */
export const status = reactive<{ requestId: string }>({ requestId: '' })
