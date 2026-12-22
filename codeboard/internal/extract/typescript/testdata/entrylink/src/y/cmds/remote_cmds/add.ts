import { serve } from '../../../handlers';

export const command = 'add <name>';
export const describe = 'Add a remote';
export const handler = (argv: unknown) => serve();
