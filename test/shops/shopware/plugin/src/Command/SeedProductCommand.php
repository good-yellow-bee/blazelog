<?php declare(strict_types=1);

namespace Blz\Trigger\Command;

use Shopware\Core\Defaults;
use Shopware\Core\Framework\Context;
use Shopware\Core\Framework\DataAbstractionLayer\EntityRepository;
use Shopware\Core\Framework\DataAbstractionLayer\Search\Criteria;
use Shopware\Core\Framework\Uuid\Uuid;
use Symfony\Component\Console\Attribute\AsCommand;
use Symfony\Component\Console\Command\Command;
use Symfony\Component\Console\Input\InputInterface;
use Symfony\Component\Console\Output\OutputInterface;

#[AsCommand(name: 'blz:seed-product', description: 'Creates a throwaway Polish product for trials')]
class SeedProductCommand extends Command
{
    public function __construct(
        private readonly EntityRepository $productRepository,
        private readonly EntityRepository $taxRepository,
    ) {
        parent::__construct();
    }

    protected function execute(InputInterface $input, OutputInterface $output): int
    {
        $context = Context::createDefaultContext();
        $taxId = $this->taxRepository->searchIds((new Criteria())->setLimit(1), $context)->firstId();
        $id = Uuid::randomHex();
        $name = 'Kubek „Zażółć gęślą jaźń”';
        $this->productRepository->create([[
            'id' => $id,
            'productNumber' => 'BLZ-POLISH-1',
            'name' => $name,
            'stock' => 10,
            'taxId' => $taxId,
            'price' => [[
                'currencyId' => Defaults::CURRENCY,
                'gross' => 19.99,
                'net' => 16.25,
                'linked' => true,
            ]],
        ]], $context);
        file_put_contents('/state/product', $name);
        return Command::SUCCESS;
    }
}
