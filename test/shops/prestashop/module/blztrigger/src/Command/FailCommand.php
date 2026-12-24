<?php
// Symfony console command: bin/console blz:fail

namespace BlzTrigger\Command;

use Symfony\Component\Console\Command\Command;
use Symfony\Component\Console\Input\InputArgument;
use Symfony\Component\Console\Input\InputInterface;
use Symfony\Component\Console\Output\OutputInterface;

class FailCommand extends Command
{
    protected static $defaultName = 'blz:fail';

    protected function configure(): void
    {
        $this->setName('blz:fail')
            ->setDescription('Throws a test exception for BlazeLog trials')
            ->addArgument('id', InputArgument::OPTIONAL, 'Trial entry ID');
    }

    protected function execute(InputInterface $input, OutputInterface $output): int
    {
        $id = (string) ($input->getArgument('id') ?: getenv('BLZ_ID'));
        $cause = new \LogicException("$id Konsola jan.kowalski@example.com, tel. 600 100 200\n\npozycja 2");
        file_put_contents(
            '/state/caused.jsonl',
            json_encode([
                'id' => $id,
                'time' => time(),
                'class' => 'LogicException',
                'file' => $cause->getFile(),
                'line' => $cause->getLine(),
            ]) . "\n",
            FILE_APPEND | LOCK_EX
        );
        throw new \RuntimeException("$id Polecenie nie powiodło się", 0, $cause);
    }
}
