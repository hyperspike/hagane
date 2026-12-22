<script context="module" lang="ts">
	export const prerender = false;
</script>

<script lang="ts">
	import Cart from '$lib/Cart.svelte';
	import { listItems } from '$lib/api';

	export let data;

	async function refresh() {
		data.items = await listItems(fetch);
	}

	async function remove(id: number) {
		await fetch(`/api/items/${id}`, { method: 'DELETE' });
	}
</script>

<svelte:component this={Cart} items={data.items} />
<Cart items={data.items} />
<button on:click={refresh}>Refresh</button>
<button on:click={() => remove(1)}>Remove</button>
<img src="/favicon.png" alt="" />
