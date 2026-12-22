export async function listItems(f: typeof fetch) {
	const res = await f('/api/items');
	return res.json();
}
