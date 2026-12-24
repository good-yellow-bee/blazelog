<?php
declare(strict_types=1);

namespace Blz\Trigger\Console;

use Magento\Catalog\Api\Data\ProductInterfaceFactory;
use Magento\Catalog\Api\ProductRepositoryInterface;
use Magento\Framework\App\Area;
use Magento\Framework\App\State;
use Symfony\Component\Console\Command\Command;
use Symfony\Component\Console\Input\InputInterface;
use Symfony\Component\Console\Output\OutputInterface;

/** A few invented products; the first name is the one the errors mention. */
class SeedCommand extends Command
{
    public function __construct(
        private readonly State $state,
        private readonly ProductInterfaceFactory $products,
        private readonly ProductRepositoryInterface $repository,
    ) {
        parent::__construct();
    }

    protected function configure(): void
    {
        $this->setName('blz:seed');
    }

    protected function execute(InputInterface $input, OutputInterface $output): int
    {
        $this->state->setAreaCode(Area::AREA_ADMINHTML);
        foreach (['Kubek „Zażółć gęślą jaźń”', 'Czajnik Żuraw', 'Łyżka Źródło'] as $n => $name) {
            $product = $this->products->create();
            $product->setSku('blz-' . $n)->setName($name)->setUrlKey('blz-' . $n)->setPrice(10 + $n)
                ->setAttributeSetId(4)->setTypeId('simple')->setStatus(1)->setVisibility(4);
            $this->repository->save($product);
        }
        return self::SUCCESS;
    }
}
