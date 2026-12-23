<?php declare(strict_types=1);

namespace Blz\Trigger\Command;

use Symfony\Component\Console\Attribute\AsCommand;
use Symfony\Component\Console\Command\Command;
use Symfony\Component\Console\Input\InputArgument;
use Symfony\Component\Console\Input\InputInterface;
use Symfony\Component\Console\Output\OutputInterface;

#[AsCommand(name: 'blz:fail', description: 'Throwaway command that fails with an exception')]
class FailCommand extends Command
{
    protected function configure(): void
    {
        $this->addArgument('id', InputArgument::REQUIRED, 'Marker ID');
    }

    protected function execute(InputInterface $input, OutputInterface $output): int
    {
        $id = (string) $input->getArgument('id');
        $e = new \RuntimeException($id . ' console command failed');
        file_put_contents('/state/caused.jsonl', json_encode([
            'id' => $id,
            'time' => time(),
            'class' => '',
            'file' => $e->getFile(),
            'line' => $e->getLine(),
        ]) . "\n", FILE_APPEND | LOCK_EX);
        throw $e;
    }
}
