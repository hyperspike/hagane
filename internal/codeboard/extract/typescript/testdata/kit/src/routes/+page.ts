export async function load({ fetch }) {
	const res = await fetch('/api/items');
	return { items: await res.json() };
}
