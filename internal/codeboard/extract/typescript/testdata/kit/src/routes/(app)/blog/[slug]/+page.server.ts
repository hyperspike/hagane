export async function load({ params }) {
	return { title: params.slug };
}

export const actions = {
	comment: async () => ({ ok: true })
};
