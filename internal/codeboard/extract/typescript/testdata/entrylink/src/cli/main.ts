import { program } from 'commander';
import { makeDbCommand } from './db';
import { userCommand } from './user';
import cache from './cache';
import * as admin from './admin';

program.name('tool');
program.addCommand(makeDbCommand());
program.addCommand(userCommand);
program.addCommand(cache);
program.addCommand(admin.makeAdmin());
program.parse();
