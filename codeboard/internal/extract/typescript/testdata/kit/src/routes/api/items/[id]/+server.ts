export async function DELETE({ params }) {
	return new Response(params.id);
}
