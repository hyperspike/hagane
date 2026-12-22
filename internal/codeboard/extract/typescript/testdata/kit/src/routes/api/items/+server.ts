import { json } from '@sveltejs/kit';

export const GET = async () => json([]);

export async function POST({ request }) {
	return json(await request.json(), { status: 201 });
}
