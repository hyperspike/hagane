#ifdef CONFIG_NET_FOO_DEBUG
static int debug = 1;
#endif

int foo_probe(void)
{
	if (IS_ENABLED(CONFIG_CRC32))
		return 1;
	return 0;
}
