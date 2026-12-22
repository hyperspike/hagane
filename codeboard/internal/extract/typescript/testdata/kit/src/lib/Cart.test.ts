import { render } from '@testing-library/svelte';
import { test } from 'vitest';
import Cart from './Cart.svelte';

test('renders', () => {
	render(Cart, { items: [] });
});
