import createClient from 'openapi-fetch'
import type { components, paths } from './schema'

export type Pet = components['schemas']['Pet']

const client = createClient<paths>({ baseUrl: '/api/v1' })

export async function getPet(petId: string): Promise<Pet | undefined> {
  const { data } = await client.GET('/pets/{petId}', { params: { path: { petId } } })
  return data
}
