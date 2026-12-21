import { Kafka } from 'kafkajs';
import { connect } from 'nats';
import cron from 'node-cron';
import { Worker } from 'bullmq';
import { ORDERS, Topics, Queue, NIGHTLY } from './topics';
import * as topics from './topics';
import { ORDER_TOPIC, PREFIX } from './constants';
import { onOrder } from './handlers';
const { SUBJECT } = require('./subjects');
const cjs = require('./cjs-topics');

const LOCAL = 'local';
let mutable = 'mutable';
declare const nc2: any;

const kafka = new Kafka({ clientId: 'x', brokers: [] });

async function start(topic: string) {
  const consumer = kafka.consumer({ groupId: 'g' });
  await consumer.subscribe({ topics: [ORDERS, Topics.Payments] });
  await consumer.run({ eachMessage: onOrder });
  const nc = await connect();
  nc.subscribe(SUBJECT, { callback: onOrder });
  nc.subscribe(`${PREFIX}.${LOCAL}`, { callback: onOrder });
  nc.subscribe(topic, { callback: onOrder });
  nc.subscribe(mutable, { callback: onOrder });
  nc.subscribe(topics.EVENTS, { callback: onOrder });
  nc.subscribe(ORDER_TOPIC + '.dlq', { callback: onOrder });
  nc.subscribe(cjs.AUDIT, { callback: onOrder });
  nc.subscribe(Topics.Nested.Deep, { callback: onOrder });
  nc.subscribe(Topics['Payments'], { callback: onOrder });
  nc.subscribe(UNKNOWN, { callback: onOrder });
  const q = Queue.Reports;
  new Worker(q, onOrder);
  new Worker(Queue.Emails, onOrder);
}

function shadow(ORDERS: string) {
  nc2.subscribe(ORDERS, { callback: onOrder });
}

cron.schedule(NIGHTLY, onOrder);

// A processor file, under a resolved queue name.
new Worker(Topics.Payments, './handlers');
