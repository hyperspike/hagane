<script lang="ts">
	import { money } from '$utils/format';
	import Badge from '$components/Badge.svelte';
	import { fade } from 'svelte/transition';
	import { tooltip } from './actions';

	export let items: { id: number; price: number }[] = [];
	let open = false;

	function toggle() {
		open = !open;
	}

	$: total = items.reduce((s, i) => s + i.price, 0);
</script>

<div class="cart" class:open transition:fade use:tooltip>
	{#if open}
		{#each items as item (item.id)}
			<Badge label={money(item.price)} />
		{/each}
	{:else if total > 0}
		<p>{total}</p>
	{/if}
	<button on:click={toggle} class="btn {open ? 'active' : ''}">{money(total)}</button>
</div>

<style>
	/* The cart grid. */
	.cart {
		display: grid;
	}
	.active {
		color: red;
	}
	:global(.btn) {
		padding: 0;
	}
</style>
