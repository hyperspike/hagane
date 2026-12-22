const cron = require('node-cron');
const CronJob = require('cron').CronJob;
const Queue = require('bull');
const program = require('commander');
const { hideBin } = require('yargs/helpers');

function tick() {}
function work(job) {}

cron.schedule('@hourly', tick);
new CronJob({ cronTime: '0 1 * * *', onTick: tick });

const jobs = new Queue('jobs');
jobs.process('*', work);

program.command('sync').action(function () { tick(); });
program.parse(process.argv);

require('yargs/yargs')(hideBin(process.argv))
  .command({ command: 'gc', handler: work })
  .argv;
