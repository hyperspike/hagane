import { Command } from 'commander';
import { serve } from '../handlers';

const cache = new Command('cache');
cache.command('clear').action(serve);
export default cache;
