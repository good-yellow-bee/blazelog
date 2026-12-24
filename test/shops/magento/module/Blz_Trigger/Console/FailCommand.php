<?php
declare(strict_types=1);

namespace Blz\Trigger\Console;

use Blz\Trigger\Model\Note;
use Symfony\Component\Console\Command\Command;
use Symfony\Component\Console\Input\InputArgument;
use Symfony\Component\Console\Input\InputInterface;
use Symfony\Component\Console\Output\OutputInterface;

/** bin/magento blz:fail <id>: a command that fails with an exception. */
class FailCommand extends Command
{
    protected function configure(): void
    {
        $this->setName('blz:fail')->addArgument('id', InputArgument::REQUIRED);
    }

    protected function execute(InputInterface $input, OutputInterface $output): int
    {
        $id = (string) $input->getArgument('id');
        $e = new \RuntimeException($id . ' console command failed');
        Note::write($id, $e);
        throw $e;
    }
}
